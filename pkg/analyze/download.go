package analyzer

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	getter "github.com/hashicorp/go-getter/v2"
	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	troubleshootscheme "github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
)

type fileContentProvider struct {
	rootDir string
}

// Analyze local will analyze a locally available (already downloaded) bundle
func AnalyzeLocal(
	ctx context.Context,
	localBundlePath string,
	analyzers []*troubleshootv1beta2.Analyze,
	hostAnalyzers []*troubleshootv1beta2.HostAnalyze,
) ([]*AnalyzeResult, error) {
	rootDir, err := FindBundleRootDir(localBundlePath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to find root dir")
	}

	fcp := fileContentProvider{rootDir: rootDir}

	analyzeResults := []*AnalyzeResult{}
	for _, analyzer := range analyzers {
		analyzeResult, err := Analyze(ctx, analyzer, fcp.getFileContents, fcp.getChildFileContents)
		if err != nil {
			klog.Errorf("An analyzer failed to run: %v", err)
			continue
		}

		// Filter nil results to prevent panic
		for _, r := range analyzeResult {
			if r != nil {
				analyzeResults = append(analyzeResults, r)
			}
		}
	}

	for _, hostAnalyzer := range hostAnalyzers {
		analyzeResult := HostAnalyze(ctx, hostAnalyzer, fcp.getFileContents, fcp.getChildFileContents)
		analyzeResults = append(analyzeResults, analyzeResult...)
	}

	return analyzeResults, nil
}

func DownloadAndAnalyze(bundleURL string, analyzersSpec string) ([]*AnalyzeResult, error) {
	tmpDir, rootDir, err := DownloadAndExtractSupportBundle(bundleURL)
	if err != nil {
		return nil, errors.Wrap(err, "failed to find root dir")
	}
	defer os.RemoveAll(tmpDir)

	var analyzers []*troubleshootv1beta2.Analyze
	hostAnalyzers := []*troubleshootv1beta2.HostAnalyze{}

	if analyzersSpec == "" {
		defaultAnalyzers, _, err := getDefaultAnalyzers()
		if err != nil {
			return nil, errors.Wrap(err, "failed to get default analyzers")
		}
		analyzers = defaultAnalyzers
	} else {
		parsedAnalyzers, parsedHostAnalyzers, err := parseAnalyzers(analyzersSpec)
		if err != nil {
			return nil, errors.Wrap(err, "failed to parse analyzers")
		}
		analyzers = parsedAnalyzers
		hostAnalyzers = parsedHostAnalyzers
	}

	return AnalyzeLocal(context.Background(), rootDir, analyzers, hostAnalyzers)
}

func DownloadAndExtractSupportBundle(bundleURL string) (string, string, error) {
	tmpDir, err := os.MkdirTemp("", "troubleshoot-k8s")
	if err != nil {
		return "", "", errors.Wrap(err, "failed to create temp dir")
	}

	if err := downloadTroubleshootBundle(bundleURL, tmpDir); err != nil {
		os.RemoveAll(tmpDir)
		return "", "", errors.Wrap(err, "failed to download bundle")
	}

	bundleDir, err := FindBundleRootDir(tmpDir)
	if err != nil {
		os.RemoveAll(tmpDir)
		return "", "", errors.Wrap(err, "failed to find root dir")
	}

	_, err = os.Stat(filepath.Join(bundleDir, constants.VERSION_FILENAME))
	if err != nil {
		os.RemoveAll(tmpDir)
		return "", "", errors.Wrap(err, "failed to read "+constants.VERSION_FILENAME)
	}

	return tmpDir, bundleDir, nil
}

func downloadTroubleshootBundle(bundleURL string, destDir string) error {
	// TODO: Move to separate package support bundle utils package
	if bundleURL[0] == os.PathSeparator {
		f, err := os.Open(bundleURL)
		if err != nil {
			return errors.Wrap(err, "failed to open support bundle")
		}
		defer f.Close()
		return ExtractTroubleshootBundle(f, destDir)
	}

	// go-getter v2 no longer ships GCS or S3 getters, which v1 registered by
	// default. Reject those schemes explicitly so the failure names the
	// scheme instead of surfacing the client's generic "error downloading".
	if u, err := url.Parse(bundleURL); err == nil && (u.Scheme == "gcs" || u.Scheme == "s3") {
		return errors.Errorf("unsupported bundle URL scheme %q: use an https:// URL or a local file path", u.Scheme)
	}

	pwd, err := os.Getwd()
	if err != nil {
		return errors.Wrap(err, "failed to get workdir")
	}

	tmpDir, err := os.MkdirTemp("", "troubleshoot")
	if err != nil {
		return errors.Wrap(err, "failed to create tmp dir")
	}
	defer os.RemoveAll(tmpDir)

	dst := filepath.Join(tmpDir, "support_bundle.tar.gz")
	client := &getter.Client{
		Decompressors: map[string]getter.Decompressor{},
	}
	_, err = client.Get(context.Background(), &getter.Request{
		Src:     bundleURL,
		Dst:     dst,
		Pwd:     pwd,
		GetMode: getter.ModeFile,
	})
	if err != nil {
		return errors.Wrap(err, "failed to read support bundle file")
	}

	f, err := os.Open(dst)
	if err != nil {
		return errors.Wrap(err, "failed to open support bundle")
	}
	defer f.Close()

	return ExtractTroubleshootBundle(f, destDir)
}

// makeExtractionDir creates shared parents (0755) and a private bundle root
// (0700), leaving permissions on existing directories unchanged.
func makeExtractionDir(dir string) error {
	const sep = string(filepath.Separator)
	prefix := filepath.VolumeName(dir)
	rest := filepath.FromSlash(dir[len(prefix):])
	if strings.HasPrefix(rest, sep) {
		prefix += sep
	}

	// Only cancel "name/.." when name is missing. An existing name could be
	// a symlink, in which case the filesystem must resolve its parent.
	var skipped []string
	for name := range strings.SplitSeq(rest, sep) {
		if name == "" || name == "." {
			continue
		}
		if name == ".." && prefix != "" {
			if _, err := os.Stat(prefix); errors.Is(err, fs.ErrNotExist) {
				skipped = append(skipped, prefix)
				prefix, _ = filepath.Split(strings.TrimSuffix(prefix, sep))
				continue
			}
		}
		prefix += name + sep
	}

	parent, _ := filepath.Split(strings.TrimSuffix(prefix, sep))
	if parent != "" {
		if err := os.MkdirAll(parent, 0755); err != nil {
			return err
		}
	}
	// The original path still needs to be walkable. A skipped directory
	// can itself be the extraction root, as in "bundle/../bundle".
	for _, path := range skipped {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	return os.MkdirAll(dir, 0700)
}

func ExtractTroubleshootBundle(reader io.Reader, destDir string) error {
	gzReader, err := gzip.NewReader(reader)
	if err != nil {
		return errors.Wrap(err, "failed to create gzip reader")
	}
	defer gzReader.Close()

	if err := makeExtractionDir(destDir); err != nil {
		return errors.Wrap(err, "failed to create extraction directory")
	}
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return errors.Wrap(err, "failed to open extraction directory")
	}
	defer root.Close()

	// A directory link can be listed after its children. Stage the payloads
	// under private names until all alias destinations are known.
	stage := ".troubleshoot-" + rand.Text()
	if err := root.Mkdir(stage, 0700); err != nil {
		return errors.Wrap(err, "failed to create staging directory")
	}
	defer root.RemoveAll(stage)
	type member struct {
		name   string
		staged string // empty for directories
		mode   os.FileMode
	}
	var members []member
	aliases := make(bundleAliases)
	tarReader := tar.NewReader(gzReader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.Wrap(err, "failed to read header from tar")
		}

		name, err := filepath.Localize(path.Clean(header.Name))
		if err != nil {
			return errors.Wrapf(err, "tar entry %q is not a local path", header.Name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			members = append(members, member{name: name, mode: header.FileInfo().Mode().Perm()})
		case tar.TypeReg:
			staged := filepath.Join(stage, strconv.Itoa(len(members)))
			if err := stageBundleFile(root, staged, header.FileInfo().Mode().Perm(), tarReader); err != nil {
				return errors.Wrapf(err, "failed to stage file %q", header.Name)
			}
			members = append(members, member{name: name, staged: staged})
		case tar.TypeSymlink:
			target, err := bundleAliasTarget(name, header.Linkname)
			if err != nil {
				return errors.Wrapf(err, "invalid symlink target for %q", header.Name)
			}
			if prev, ok := aliases[name]; ok && prev != target {
				return errors.Errorf("conflicting targets for symlink %q", name)
			}
			aliases[name] = target
		}
	}

	aliases, err = aliases.resolveParents()
	if err != nil {
		return errors.Wrap(err, "failed to resolve directory aliases")
	}
	for _, entry := range members {
		name, err := aliases.memberPath(entry.name)
		if err != nil {
			return errors.Wrapf(err, "failed to resolve archive entry %q", entry.name)
		}
		if entry.staged == "" {
			if err := root.MkdirAll(name, entry.mode); err != nil {
				return errors.Wrapf(err, "failed to create directory %q", name)
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return errors.Wrapf(err, "failed to create parent directory for %q", name)
		}
		// Replace the directory entry without opening an existing link for writing.
		if err := root.Rename(entry.staged, name); err != nil {
			return errors.Wrapf(err, "failed to extract file %q", name)
		}
	}

	return createBundleAliases(root, aliases)
}

// Bound alias expansion when the archive contains cycles.
const maxBundleAliasDepth = 40

type bundleAliases map[string]string

func createBundleAliases(root *os.Root, aliases bundleAliases) (err error) {
	var created []string
	defer func() {
		if err != nil {
			for i := len(created) - 1; i >= 0; i-- {
				if cleanupErr := root.Remove(created[i]); cleanupErr != nil {
					klog.Warningf("Failed to remove symlink %q: %v", created[i], cleanupErr)
				}
			}
		}
	}()

	// Create links only after all regular files have been written, so archive
	// links cannot redirect file writes. Relative links can be checked by Root.
	for name, target := range aliases {
		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return errors.Wrapf(err, "failed to create parent directory for symlink %q", name)
		}
		if err := root.Symlink(target, name); err != nil {
			if errors.Is(err, fs.ErrExist) {
				if existing, readErr := root.Readlink(name); readErr == nil && existing == target {
					continue
				}
			}
			return errors.Wrapf(err, "failed to create symlink %q", name)
		}
		created = append(created, name)
	}

	// Stat through Root after all links exist so directory aliases and chains
	// work. A missing target within Root is a valid dangling link.
	for name := range aliases {
		info, err := root.Stat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.Wrapf(err, "failed to validate symlink %q", name)
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return errors.Errorf("symlink %q must target a regular file or directory", name)
		}
	}
	return nil
}

// A link inside another directory alias is relative to the resolved
// directory. Index these links by their actual locations before placing files.
func (aliases bundleAliases) resolveParents() (bundleAliases, error) {
	for range maxBundleAliasDepth {
		next := make(bundleAliases, len(aliases))
		changed := false
		for name, target := range aliases {
			resolved, err := aliases.memberPath(name)
			if err != nil {
				return nil, err
			}
			if prior, ok := next[resolved]; ok && prior != target {
				return nil, errors.Errorf("conflicting targets for symlink %q", resolved)
			}
			next[resolved] = target
			changed = changed || name != resolved
		}
		if !changed {
			return aliases, nil
		}
		aliases = next
	}
	return nil, errors.New("too many nested directory aliases")
}

// Only expand parent components, never a link at the file itself. Resolve the
// outermost alias first, so each relative target uses its real parent.
func (aliases bundleAliases) memberPath(name string) (string, error) {
	if len(aliases) == 0 {
		return name, nil
	}
resolve:
	for range maxBundleAliasDepth {
		for i := range name {
			if name[i] != filepath.Separator {
				continue
			}
			if target, ok := aliases[name[:i]]; ok {
				name = filepath.Join(filepath.Dir(name[:i]), target, name[i+1:])
				if !filepath.IsLocal(name) {
					return "", errors.New("directory alias resolves outside the bundle")
				}
				continue resolve
			}
		}
		return name, nil
	}
	return "", errors.Errorf("too many directory aliases resolving %q", name)
}

func stageBundleFile(root *os.Root, tempName string, mode os.FileMode, reader io.Reader) error {
	file, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, reader)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func bundleAliasTarget(name, target string) (string, error) {
	if target == "" || path.IsAbs(target) || filepath.VolumeName(filepath.FromSlash(target)) != "" {
		return "", errors.New("target must be a relative archive path")
	}
	dir := filepath.Dir(name)
	localTarget, err := filepath.Localize(path.Join(filepath.ToSlash(dir), target))
	if err != nil {
		return "", err
	}
	return filepath.Rel(dir, localTarget)
}

func parseAnalyzers(spec string) ([]*troubleshootv1beta2.Analyze, []*troubleshootv1beta2.HostAnalyze, error) {
	troubleshootscheme.AddToScheme(scheme.Scheme)

	convertedSpec, err := docrewrite.ConvertToV1Beta2([]byte(spec))
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to convert to v1beta2")
	}

	obj, gvk, err := docrewrite.Decode(scheme.Codecs.UniversalDeserializer(), convertedSpec)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to decode analyzers")
	}

	// SupportBundle overwrites Analyzer if defined
	if gvk.Group == "troubleshoot.sh" && gvk.Version == "v1beta2" && gvk.Kind == "SupportBundle" {
		supportBundle := obj.(*troubleshootv1beta2.SupportBundle)
		return supportBundle.Spec.Analyzers, supportBundle.Spec.HostAnalyzers, nil
	} else if gvk.Group == "troubleshoot.sh" && gvk.Version == "v1beta2" && gvk.Kind == "Analyzer" {
		analyzer := obj.(*troubleshootv1beta2.Analyzer)
		return analyzer.Spec.Analyzers, analyzer.Spec.HostAnalyzers, nil
	}

	return nil, nil, errors.Errorf("invalid gvk %q", gvk)
}

func getDefaultAnalyzers() ([]*troubleshootv1beta2.Analyze, []*troubleshootv1beta2.HostAnalyze, error) {
	spec := `apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
metadata:
  name: defaultAnalyzers
spec:
  analyzers:
    - clusterVersion:
        outcomes:
          - fail:
              when: "< 1.13.0"
              message: The application requires at Kubernetes 1.13.0 or later, and recommends 1.15.0.
              uri: https://www.kubernetes.io
          - warn:
              when: "< 1.15.0"
              message: Your cluster meets the minimum version of Kubernetes, but we recommend you update to 1.15.0 or later.
              uri: https://kubernetes.io
          - pass:
              when: ">= 1.15.0"
              message: Your cluster meets the recommended and required versions of Kubernetes.`

	return parseAnalyzers(spec)
}

// FindBundleRootDir detects whether the bundle is stored inside a subdirectory or not.
// returns the subdirectory path if so, otherwise, returns the path unchanged
func FindBundleRootDir(localBundlePath string) (string, error) {
	f, err := os.Open(localBundlePath)
	if err != nil {
		return "", errors.Wrap(err, "failed to open bundle dir")
	}
	defer f.Close()

	names, err := f.Readdirnames(0)
	if err != nil {
		return "", errors.Wrap(err, "failed to read dirnames")
	}

	if len(names) == 0 {
		return "", errors.New("bundle directory is empty")
	}

	isInSubDir := true
	for _, name := range names {
		if name == constants.VERSION_FILENAME {
			isInSubDir = false
			break
		}
	}

	if isInSubDir {
		return filepath.Join(localBundlePath, names[0]), nil
	}

	return localBundlePath, nil
}

func (f fileContentProvider) getFileContents(fileName string) ([]byte, error) {
	contents, err := os.ReadFile(filepath.Join(f.rootDir, fileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &types.NotFoundError{Name: fileName}
		}
		return nil, err
	}
	return contents, nil
}

func excludeFilePaths(files, excludeFiles []string) []string {
	mapExcludeFiles := make(map[string]struct{}, len(excludeFiles))

	for _, path := range excludeFiles {
		mapExcludeFiles[path] = struct{}{}
	}

	var nonexcludedFiles []string

	for _, path := range files {
		if _, found := mapExcludeFiles[path]; !found {
			nonexcludedFiles = append(nonexcludedFiles, path)
		}
	}

	return nonexcludedFiles
}

func (f fileContentProvider) getChildFileContents(dirName string, excludeFiles []string) (map[string][]byte, error) {
	files, err := filepath.Glob(filepath.Join(f.rootDir, dirName))
	if err != nil {
		return nil, errors.Wrapf(err, "invalid glob %q", dirName)
	}

	if len(excludeFiles) > 0 {
		excludeFileNames := []string{}
		for _, excludeFile := range excludeFiles {
			excludeFileName, err := filepath.Glob(filepath.Join(f.rootDir, excludeFile))
			if err != nil {
				return nil, errors.Wrapf(err, "invalid glob %q", excludeFile)
			}
			excludeFileNames = append(excludeFileNames, excludeFileName...)
		}
		files = excludeFilePaths(files, excludeFileNames)
	}

	fileArr := map[string][]byte{}
	for _, filePath := range files {
		bytes, err := os.ReadFile(filePath)
		if err != nil {
			return nil, errors.Wrapf(err, "read %q", filePath)
		}
		fileArr[filePath] = bytes
	}
	return fileArr, nil
}
