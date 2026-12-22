package collect

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"golang.org/x/sync/errgroup"
	"k8s.io/klog/v2"
)

// Default cap on concurrent file redactors. Archives can in turn start
// additional workers for their contents.
const DefaultMaxConcurrentRedactors = 10

// MaxConcurrentRedactorsEnvVar is the environment variable name used to
// override DefaultMaxConcurrentRedactors at runtime. Operators set this on
// the support-bundle binary (e.g. inside a Job/initContainer) when the
// default ceiling becomes a bottleneck for very large bundles.
const MaxConcurrentRedactorsEnvVar = "TROUBLESHOOT_MAX_CONCURRENT_REDACTORS"

// maxConcurrentRedactors returns the active cap on concurrent redactors.
// It reads MaxConcurrentRedactorsEnvVar; if unset, empty, non-numeric, or
// <= 0 it falls back to DefaultMaxConcurrentRedactors (with a klog warning
// for non-empty invalid input so silent misconfiguration is hard to miss).
func maxConcurrentRedactors() int {
	raw, ok := os.LookupEnv(MaxConcurrentRedactorsEnvVar)
	if !ok || raw == "" {
		return DefaultMaxConcurrentRedactors
	}

	n, err := strconv.Atoi(raw)
	if err != nil {
		klog.Warningf("Invalid %s=%q (not an integer); falling back to default %d", MaxConcurrentRedactorsEnvVar, raw, DefaultMaxConcurrentRedactors)
		return DefaultMaxConcurrentRedactors
	}
	if n <= 0 {
		klog.Warningf("Invalid %s=%d (must be > 0); falling back to default %d", MaxConcurrentRedactorsEnvVar, n, DefaultMaxConcurrentRedactors)
		return DefaultMaxConcurrentRedactors
	}

	if n != DefaultMaxConcurrentRedactors {
		klog.Infof("Overriding concurrent redactor cap: %s=%d (default %d)", MaxConcurrentRedactorsEnvVar, n, DefaultMaxConcurrentRedactors)
	}
	return n
}

type redactionTarget struct {
	data         []byte
	aliases      []string
	keepBuiltins bool
}

func isRedactionArchive(name string) bool {
	return filepath.Ext(name) == ".tar" || filepath.Ext(name) == ".tgz" || strings.HasSuffix(name, ".tar.gz")
}

// Group the names of each file before any worker can replace it. A selector
// may match an alias, the target, or both, but the file is only redacted once.
func redactionTargets(bundlePath string, input CollectorResult, policy redact.Policy) (map[string]redactionTarget, error) {
	targets := make(map[string]redactionTarget, len(input))
	var root string
	linkedDirs := map[string]bool{}
	for name, data := range input {
		if data != nil {
			// In memory each key is a file. Sharing a byte slice says nothing
			// about which file selectors should apply.
			target := targets[name]
			target.data = data
			targets[name] = target
			continue
		}
		if bundlePath == "" {
			continue
		}
		filename := filepath.Join(bundlePath, name)
		info, err := os.Lstat(filename)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, errors.Wrap(err, "failed to stat file")
		}
		if info.Mode()&os.ModeSymlink == 0 {
			// An alias may have been encountered before its target.
			if _, ok := targets[name]; !ok {
				targets[name] = redactionTarget{}
			}
			continue
		}

		if root == "" {
			abs, err := filepath.Abs(bundlePath)
			if err != nil {
				return nil, errors.Wrap(err, "failed to get absolute bundle path")
			}
			root, err = filepath.EvalSymlinks(abs)
			if err != nil {
				return nil, errors.Wrap(err, "failed to resolve bundle path")
			}
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, name))
		if os.IsNotExist(err) {
			continue // Preserve dangling links.
		}
		if err != nil {
			return nil, errors.Wrap(err, "failed to resolve symlink")
		}
		file, err := filepath.Rel(root, resolved)
		if err != nil {
			return nil, errors.Wrap(err, "failed to get relative path")
		}
		if !filepath.IsLocal(file) {
			return nil, errors.Errorf("symlink %q points outside the bundle", name)
		}
		info, err = os.Stat(resolved)
		if err != nil {
			return nil, errors.Wrap(err, "failed to stat symlink target")
		}
		if info.IsDir() {
			// The bundle walk visits directory contents only by their real paths.
			if policy.HasCustomFileSelectors() {
				return nil, errors.Errorf("cannot apply file selectors with directory symlink %q (remove the symlink or use only global redactors)", name)
			}
			linkedDirs[file] = true
			continue
		}
		target := targets[file]
		target.aliases = append(target.aliases, name)
		targets[file] = target
	}
	// The walk cannot enumerate aliases reached through directory symlinks.
	// Keep built-ins for affected files, including links into or out of those
	// directories. Unrelated files can still use exclusions.
	if policy.HasExclusions() && len(linkedDirs) > 0 {
		underLink := func(name string) bool {
			for dir := filepath.Dir(strings.TrimPrefix(name, "/")); ; dir = filepath.Dir(dir) {
				if linkedDirs[dir] {
					return true
				}
				if dir == filepath.Dir(dir) {
					return false
				}
			}
		}
		for file, target := range targets {
			if underLink(file) || slices.ContainsFunc(target.aliases, underLink) {
				target.keepBuiltins = true
				targets[file] = target
			}
		}
	}
	return targets, nil
}

func RedactResult(bundlePath string, input CollectorResult, additionalRedactors []*troubleshootv1beta2.Redact) error {
	return RedactResultWithPolicy(bundlePath, input, redact.Policy{Custom: additionalRedactors})
}

// RedactResultWithPolicy redacts collected files using a validated bundle policy.
func RedactResultWithPolicy(bundlePath string, input CollectorResult, policy redact.Policy) error {
	return redactResult(bundlePath, input, policy, nil)
}

func redactResult(bundlePath string, input CollectorResult, policy redact.Policy, headers map[string]*tar.Header) error {
	targets, err := redactionTargets(bundlePath, input, policy)
	if err != nil {
		return err
	}

	var workers errgroup.Group
	workers.SetLimit(maxConcurrentRedactors())
	var memoryMu sync.Mutex
	for file, target := range targets {
		// Keep selectors written for the original archive name working.
		if header := headers[file]; header != nil && header.Name != file {
			target.aliases = append(target.aliases, header.Name)
		}
		workers.Go(func() error {
			data, err := target.redactFile(bundlePath, file, policy)
			if err != nil {
				return errors.Wrapf(err, "failed to redact %s", file)
			}
			if data != nil {
				memoryMu.Lock()
				input[file] = data
				memoryMu.Unlock()
			}
			return nil
		})
	}
	// Finish all writes before the caller can clean up the working directory.
	return workers.Wait()
}

// Return bytes only when the caller needs to update an in-memory result.
// Select rules before opening the file so a fully excluded file stays untouched.
func (target redactionTarget) redactFile(bundlePath, file string, policy redact.Policy) ([]byte, error) {
	// With exclusions, an archive extension on any alias protects the
	// members. Use that name for the format only, never for writing.
	var archive string
	if isRedactionArchive(file) {
		archive = file
	} else if policy.HasExclusions() {
		// Use the lexically first archive alias regardless of map order.
		for _, alias := range target.aliases {
			if isRedactionArchive(alias) && (archive == "" || alias < archive) {
				archive = alias
			}
		}
	}
	var rules redact.FileRedactor
	if archive == "" {
		if target.keepBuiltins {
			policy = policy.WithoutExclusions()
		}
		var err error
		rules, err = policy.ForFile(file, target.aliases)
		if err != nil {
			return nil, err
		}
		// In-memory data destined for disk still needs to be written.
		if rules.Empty() && (target.data == nil || bundlePath == "") {
			return nil, nil
		}
	}

	// Use a private map so no worker reads the shared map during a write.
	result := CollectorResult{file: target.data}
	reader, err := result.GetReader(bundlePath, file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Close before rewriting the source on Windows, including on error paths.
	closeReader := sync.OnceValue(reader.Close)
	defer closeReader()

	if archive == "" {
		redacted := rules.Redact(reader)
		if bundlePath == "" {
			return io.ReadAll(redacted)
		}
		return nil, replaceFile(filepath.Join(bundlePath, file), redacted, closeReader)
	}

	tmpDir, err := os.MkdirTemp("", "troubleshoot-subresult-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	members, headers, err := decompressFile(tmpDir, reader, archive)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decompress archive")
	}
	if err := closeReader(); err != nil {
		return nil, err
	}
	// A bundle-relative exclusion cannot opt out a same-named archive member.
	if err := redactResult(tmpDir, members, policy.WithoutExclusions(), headers); err != nil {
		return nil, err
	}

	dst, err := result.GetWriter(bundlePath, file)
	if err != nil {
		return nil, err
	}
	err = compressFiles(tmpDir, members, headers, dst, archive)
	closeErr := result.CloseWriter(bundlePath, file, dst)
	if err != nil {
		return nil, errors.Wrap(err, "failed to re-compress archive")
	}
	return result[file], closeErr
}

func compressFiles(bundlePath string, result CollectorResult, tarHeaders map[string]*tar.Header, fw io.Writer, dstFilename string) error {
	var zw *gzip.Writer
	if filepath.Ext(dstFilename) != ".tar" {
		zw = gzip.NewWriter(fw)
		fw = zw
	}
	tw := tar.NewWriter(fw)
	for subPath := range result {
		srcFilename := filepath.Join(bundlePath, subPath)
		fileStat, err := os.Stat(srcFilename)
		if err != nil {
			return errors.Wrap(err, "failed to stat source file")
		}

		// Write the relative name and the size after redaction.
		header := tarHeaders[subPath]
		header.Name = subPath
		header.Size = fileStat.Size()
		if err := tw.WriteHeader(header); err != nil {
			return errors.Wrap(err, "failed to write tar header")
		}
		fr, err := os.Open(srcFilename)
		if err != nil {
			return errors.Wrap(err, "failed to open source file")
		}
		_, err = io.Copy(tw, fr)
		_ = fr.Close()
		if err != nil {
			return errors.Wrap(err, "failed to write tar data")
		}
	}

	if err := tw.Close(); err != nil {
		return err
	}
	if zw != nil {
		return zw.Close()
	}

	return nil
}

func decompressFile(dstDir string, tarFile io.Reader, filename string) (CollectorResult, map[string]*tar.Header, error) {
	result := NewResult()

	var tarReader *tar.Reader
	var zr *gzip.Reader
	var err error
	if filepath.Ext(filename) != ".tar" {
		zr, err = gzip.NewReader(tarFile)
		if err != nil {
			return nil, nil, err
		}
		defer zr.Close()
		tarReader = tar.NewReader(zr)
	} else {
		tarReader = tar.NewReader(tarFile)
	}

	tarHeaders := make(map[string]*tar.Header)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		// With tarinsecurepath=0, Next returns the header alongside this
		// error. Validate the relative name ourselves before extracting it.
		if err != nil && err != tar.ErrInsecurePath {
			return nil, nil, err
		}
		if !header.FileInfo().Mode().IsRegular() {
			continue
		}
		// KOTS app-version archives prefix each member with a single slash.
		// Strip it before checking locality so /../ still fails validation.
		name := strings.TrimPrefix(header.Name, "/")
		if !filepath.IsLocal(name) {
			return nil, nil, errors.New("archive member path is outside the bundle")
		}
		// Preserve exact repeats, but don't let distinct names overwrite the
		// same file. Check the private extraction directory to catch aliases
		// such as ./app.yaml and case differences on insensitive filesystems.
		if prev := tarHeaders[name]; prev == nil || prev.Name != header.Name {
			if _, err := os.Lstat(filepath.Join(dstDir, name)); err == nil {
				return nil, nil, errors.New("conflicting archive member paths")
			} else if !os.IsNotExist(err) {
				return nil, nil, errors.Wrap(err, "failed to check archive member path")
			}
		}
		if err := result.SaveResult(dstDir, name, tarReader); err != nil {
			return nil, nil, errors.Wrap(err, "failed to extract archive member")
		}
		tarHeaders[name] = header
	}

	return result, tarHeaders, nil
}
