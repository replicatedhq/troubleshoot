package collect

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"maps"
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

// SymLinkResult shares a slice between all names of an in-memory file.
// Compare the backing storage, not the contents of independent files.
func memoryRedactionTargets(input CollectorResult) map[string]redactionTarget {
	type buffer struct {
		start *byte
		size  int
	}
	names := make(map[buffer]string)
	targets := make(map[string]redactionTarget, len(input))
	// Use a stable report name. Prefer canonical pod logs over both
	// named collector aliases and legacy analyzer keys.
	const podLogs = constants.CLUSTER_RESOURCES_DIR + "/" + constants.CLUSTER_RESOURCES_PODS_LOGS + "/"
	files := slices.SortedFunc(maps.Keys(input), func(a, b string) int {
		aLog, bLog := strings.HasPrefix(filepath.ToSlash(a), podLogs), strings.HasPrefix(filepath.ToSlash(b), podLogs)
		if aLog == bLog {
			return strings.Compare(a, b)
		}
		if aLog {
			return -1
		}
		return 1
	})
	for _, name := range files {
		data := input[name]
		if data == nil {
			continue
		}
		if len(data) > 0 {
			key := buffer{&data[0], len(data)}
			if file, ok := names[key]; ok {
				target := targets[file]
				target.aliases = append(target.aliases, name)
				targets[file] = target
				continue
			}
			names[key] = name
		}
		targets[name] = redactionTarget{data: data}
	}
	return targets
}

// Group the names of each file before any worker can replace it. A selector
// may match an alias, the target, or both, but the file is only redacted once.
func redactionTargets(bundlePath string, input CollectorResult, hasFileSelectors bool) (map[string]redactionTarget, error) {
	if bundlePath == "" {
		return memoryRedactionTargets(input), nil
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
			if hasFileSelectors {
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
	if len(linkedDirs) > 0 {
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
	targets, err := redactionTargets(bundlePath, input, policy.HasCustomFileSelectors())
	if err != nil {
		return err
	}

	var wg sync.WaitGroup
	var memoryMu sync.Mutex
	// Each worker reports at most one error, so workers can finish before errors are read.
	errorCh := make(chan error, len(targets))
	limitCh := make(chan struct{}, maxConcurrentRedactors())
	defer close(limitCh)

	for file, target := range targets {
		limitCh <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-limitCh }()

			isArchive := filepath.Ext(file) == ".tar" || filepath.Ext(file) == ".tgz" || strings.HasSuffix(file, ".tar.gz")
			var rules redact.FileRedactor
			if !isArchive {
				filePolicy := policy
				if target.keepBuiltins {
					filePolicy = policy.WithoutExclusions()
				}
				var err error
				rules, err = filePolicy.ForFile(file, target.aliases)
				if err != nil {
					errorCh <- errors.Wrap(err, "failed to redact io stream")
					return
				}
				// In-memory data destined for disk still needs to be written.
				if rules.Empty() && (target.data == nil || bundlePath == "") {
					return
				}
			}

			var reader io.Reader
			var readerCloseFn func() error
			if target.data == nil {
				klog.V(4).Infof("Redacting %s (aliases: %v)", file, target.aliases)
				r, err := input.GetReader(bundlePath, file)
				if err != nil {
					if os.IsNotExist(errors.Cause(err)) {
						return
					}
					errorCh <- errors.Wrap(err, "failed to get reader")
					return
				}

				reader = r
				readerCloseFn = r.Close // Ensure we close the file later
			} else {
				// Collected contents are in memory. Get a reader to the memory buffer.
				reader = bytes.NewReader(target.data)
				readerCloseFn = func() error { return nil } // No-op for in-memory data
			}

			// Ensure the reader is eventually closed even on error paths.
			// This defer is guarded by setting readerCloseFn to nil after any explicit close
			// to prevent double-closing (notably when we must close before rewriting files on Windows).
			defer func() {
				if readerCloseFn != nil {
					if err := readerCloseFn(); err != nil {
						klog.Warningf("Failed to close reader for %s: %v", file, err)
					}
				}
			}()

			// If the file is .tar, .tgz or .tar.gz, it must not be redacted. Instead it is
			// decompressed and each file inside the tar redacted and compressed back into the archive.
			if isArchive {
				tmpDir, err := os.MkdirTemp("", "troubleshoot-subresult-")
				if err != nil {
					errorCh <- errors.Wrap(err, "failed to create temp dir")
					return
				}
				defer os.RemoveAll(tmpDir)

				subResult, tarHeaders, err := decompressFile(tmpDir, reader, file)
				if err != nil {
					errorCh <- errors.Wrap(err, "failed to decompress file")
					return
				}

				// Close the reader before we write back to the same file path (Windows safety)
				if err := readerCloseFn(); err != nil {
					klog.Warningf("Failed to close reader for %s: %v", file, err)
					errorCh <- errors.Wrap(err, "failed to close reader")
					return
				}
				readerCloseFn = nil

				// Archive members have their own namespace. A bundle-relative
				// exclusion must not disable built-ins on a same-named member.
				err = RedactResultWithPolicy(tmpDir, subResult, policy.WithoutExclusions())
				if err != nil {
					errorCh <- errors.Wrap(err, "failed to redact file")
					return
				}

				dstFilename := filepath.Join(bundlePath, file)
				err = compressFiles(tmpDir, subResult, tarHeaders, dstFilename)
				if err != nil {
					errorCh <- errors.Wrap(err, "failed to re-compress file")
					return
				}

				os.RemoveAll(tmpDir) // ensure clean up on each iteration in addition to the defer

				//Content of the tar file was redacted. return to next file.
				return
			}

			redacted := rules.Redact(reader)
			if bundlePath == "" {
				data, err := io.ReadAll(redacted)
				if err != nil {
					errorCh <- errors.Wrapf(err, "failed to read redacted data for %s", file)
					return
				}
				// Workers read from targets, so only the map assignment needs a lock.
				memoryMu.Lock()
				input[file] = data
				for _, alias := range target.aliases {
					input[alias] = data
				}
				memoryMu.Unlock()
				return
			}

			err := replaceFile(filepath.Join(bundlePath, file), redacted, func() error {
				closeReader := readerCloseFn
				readerCloseFn = nil
				return closeReader()
			})
			if err != nil {
				errorCh <- errors.Wrapf(err, "failed to create redacted result for %s", file)
			}
		}()
	}

	// Finish all writes before the caller can clean up the working directory.
	wg.Wait()
	close(errorCh)
	return <-errorCh // nil if every worker succeeded
}

func compressFiles(bundlePath string, result CollectorResult, tarHeaders map[string]*tar.Header, dstFilename string) error {
	fw, err := os.Create(dstFilename)
	if err != nil {
		return errors.Wrap(err, "failed to open destination file")
	}
	defer fw.Close()

	var tw *tar.Writer
	var zw *gzip.Writer
	if filepath.Ext(dstFilename) != ".tar" {
		zw = gzip.NewWriter(fw)
		tw = tar.NewWriter(zw)
		defer zw.Close()
	} else {
		tw = tar.NewWriter(fw)
	}
	defer tw.Close()

	for subPath := range result {
		if tarHeaders[subPath].FileInfo().IsDir() {
			err := tw.WriteHeader(tarHeaders[subPath])
			if err != nil {
				return err
			}
			continue
		}

		srcFilename := filepath.Join(bundlePath, subPath)
		fileStat, err := os.Stat(srcFilename)
		if err != nil {
			return errors.Wrap(err, "failed to stat source file")
		}

		fr, err := os.Open(srcFilename)
		if err != nil {
			return errors.Wrap(err, "failed to open source file")
		}
		defer fr.Close()

		//File size must be recalculated in case the redactor added some bytes while redacting.
		tarHeaders[subPath].Size = fileStat.Size()
		err = tw.WriteHeader(tarHeaders[subPath])
		if err != nil {
			return errors.Wrap(err, "failed to write tar header")
		}
		_, err = io.Copy(tw, fr)
		if err != nil {
			return errors.Wrap(err, "failed to write tar data")
		}

		_ = fr.Close()
	}

	err = tw.Close()
	if err != nil {
		return err
	}
	if filepath.Ext(dstFilename) != ".tar" {
		err = zw.Close()
		if err != nil {
			return err
		}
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
		result.SaveResult(dstDir, header.Name, tarReader)
		tarHeaders[header.Name] = header

	}

	return result, tarHeaders, nil
}
