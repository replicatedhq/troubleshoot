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
	"github.com/replicatedhq/troubleshoot/pkg/constants"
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

// savePodLogs links either <pod>/<container>.log or <pod>.log, optionally
// prefixed by a collector name. It uses the same layout for previous logs.
func isPodLogAlias(file, name string) bool {
	pod := filepath.Base(filepath.Dir(file))
	log := filepath.Base(file)
	base := filepath.Base(name)
	return strings.HasSuffix("/"+filepath.ToSlash(name), "/"+pod+"/"+log) ||
		base == pod+".log" ||
		(strings.HasSuffix(log, "-previous.log") && base == pod+"-previous.log")
}

// SymLinkResult shares a slice between all names of an in-memory file.
// Group by backing storage so equal contents in independent files stay separate.
func memoryRedactionTargets(input CollectorResult, hasExclusions bool) map[string]redactionTarget {
	type buffer struct {
		start *byte
		size  int
	}
	groups := make(map[buffer][]string)
	targets := make(map[string]redactionTarget, len(input))
	for name, data := range input {
		if len(data) == 0 {
			if data != nil {
				targets[name] = redactionTarget{data: data}
			}
			continue
		}
		key := buffer{&data[0], len(data)}
		groups[key] = append(groups[key], name)
	}

	// For pod logs prefer the collector path over legacy analyzer keys.
	const podLogs = constants.CLUSTER_RESOURCES_DIR + "/" + constants.CLUSTER_RESOURCES_PODS_LOGS + "/"
	for _, names := range groups {
		slices.Sort(names)
		i := slices.IndexFunc(names, func(name string) bool { return strings.HasPrefix(filepath.ToSlash(name), podLogs) })
		if i > 0 {
			names[0], names[i] = names[i], names[0]
		}
		file := names[0]
		target := redactionTarget{data: input[file]}
		for _, name := range names[1:] {
			// Without exclusions a reused buffer does not establish an alias
			// unless the paths match the pod log collector's layout.
			if hasExclusions || (i >= 0 && isPodLogAlias(file, name)) {
				target.aliases = append(target.aliases, name)
			} else {
				targets[name] = redactionTarget{data: input[name]}
			}
		}
		targets[file] = target
	}
	return targets
}

// Group the names of each file before any worker can replace it. A selector
// may match an alias, the target, or both, but the file is only redacted once.
func redactionTargets(bundlePath string, input CollectorResult, policy redact.Policy) (map[string]redactionTarget, error) {
	if bundlePath == "" && (policy.HasExclusions() || policy.HasCustomFileSelectors()) {
		return memoryRedactionTargets(input, policy.HasExclusions()), nil
	}
	targets := make(map[string]redactionTarget, len(input))
	var root string
	linkedDirs := map[string]bool{}
	for name, data := range input {
		if data != nil {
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
	targets, err := redactionTargets(bundlePath, input, policy)
	if err != nil {
		return err
	}

	var workers errgroup.Group
	workers.SetLimit(maxConcurrentRedactors())
	var memoryMu sync.Mutex
	for file, target := range targets {
		workers.Go(func() error {
			data, err := target.redactFile(bundlePath, file, policy)
			if err != nil {
				return errors.Wrapf(err, "failed to redact %s", file)
			}
			if data != nil {
				memoryMu.Lock()
				input[file] = data
				for _, alias := range target.aliases {
					input[alias] = data
				}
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
		// Match the lexical order of in-memory aliases on disk as well.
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
	if err := RedactResultWithPolicy(tmpDir, members, policy.WithoutExclusions()); err != nil {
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

		// Redaction may have changed the member size.
		tarHeaders[subPath].Size = fileStat.Size()
		if err := tw.WriteHeader(tarHeaders[subPath]); err != nil {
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
		if err != nil {
			if err != io.EOF {
				return nil, nil, err
			}
			break
		}
		if !header.FileInfo().Mode().IsRegular() {
			continue
		}
		if !filepath.IsLocal(header.Name) {
			return nil, nil, errors.New("archive member path is outside the bundle")
		}
		if err := result.SaveResult(dstDir, header.Name, tarReader); err != nil {
			return nil, nil, errors.Wrap(err, "failed to extract archive member")
		}
		tarHeaders[header.Name] = header
	}

	return result, tarHeaders, nil
}
