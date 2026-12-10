package analyzer

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	getter "github.com/hashicorp/go-getter"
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
	err = getter.GetFile(dst, bundleURL, func(c *getter.Client) error {
		c.Pwd = pwd
		c.Decompressors = map[string]getter.Decompressor{}
		return nil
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

func ExtractTroubleshootBundle(reader io.Reader, destDir string) error {
	gzReader, err := gzip.NewReader(reader)
	if err != nil {
		return errors.Wrap(err, "failed to create gzip reader")
	}
	defer gzReader.Close()

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return errors.Wrap(err, "failed to create extraction directory")
	}
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return errors.Wrap(err, "failed to open extraction directory")
	}
	defer root.Close()

	var aliases []bundleAlias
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
			if err := root.MkdirAll(name, header.FileInfo().Mode().Perm()); err != nil {
				return errors.Wrapf(err, "failed to create directory %q", header.Name)
			}
		case tar.TypeReg:
			if err := extractBundleFile(root, name, header.FileInfo().Mode().Perm(), tarReader); err != nil {
				return errors.Wrapf(err, "failed to extract file %q", header.Name)
			}
		case tar.TypeSymlink:
			target, err := bundleAliasTarget(name, header.Linkname)
			if err != nil {
				return errors.Wrapf(err, "invalid symlink target for %q", header.Name)
			}
			aliases = append(aliases, bundleAlias{name: name, target: target})
		}
	}

	return createBundleAliases(root, aliases)
}

type bundleAlias struct {
	name   string
	target string
}

func createBundleAliases(root *os.Root, aliases []bundleAlias) (err error) {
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
	for _, link := range aliases {
		if err := root.MkdirAll(filepath.Dir(link.name), 0755); err != nil {
			return errors.Wrapf(err, "failed to create parent directory for symlink %q", link.name)
		}
		if err := root.Symlink(link.target, link.name); err != nil {
			if errors.Is(err, fs.ErrExist) {
				if existing, readErr := root.Readlink(link.name); readErr == nil && existing == link.target {
					continue
				}
			}
			return errors.Wrapf(err, "failed to create symlink %q", link.name)
		}
		created = append(created, link.name)
	}

	// Stat through Root after all links exist so directory aliases and chains
	// work. A missing target within Root is a valid dangling link.
	for _, link := range aliases {
		info, err := root.Stat(link.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.Wrapf(err, "failed to validate symlink %q", link.name)
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return errors.Errorf("symlink %q must target a regular file or directory", link.name)
		}
	}
	return nil
}

func extractBundleFile(root *os.Root, name string, mode os.FileMode, reader io.Reader) error {
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0755); err != nil {
		return err
	}

	// Stage beside the destination and replace the directory entry. Opening an
	// existing entry for writing could modify the target of a link.
	tempName := filepath.Join(dir, ".troubleshoot-"+rand.Text())
	file, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tempName)

	_, copyErr := io.Copy(file, reader)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(tempName, name)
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
	decode := scheme.Codecs.UniversalDeserializer().Decode

	convertedSpec, err := docrewrite.ConvertToV1Beta2([]byte(spec))
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to convert to v1beta2")
	}

	obj, gvk, err := decode(convertedSpec, nil, nil)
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
