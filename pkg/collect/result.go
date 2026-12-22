package collect

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pkg/errors"
	"k8s.io/klog/v2"
)

type CollectorResult map[string][]byte

func NewResult() CollectorResult {
	return map[string][]byte{}
}

// SymLinkResult creates a symlink (relativeLinkPath) of relativeFilePath in the bundle. If bundlePath
// is empty, no symlink is created. The relativeLinkPath is always saved in the result map.
func (r CollectorResult) SymLinkResult(bundlePath, relativeLinkPath, relativeFilePath string) error {
	// We should have saved the result this symlink is pointing to prior to creating it
	klog.V(4).Info("Creating symlink ", relativeLinkPath, " -> ", relativeFilePath)
	data, ok := r[relativeFilePath]
	if !ok {
		return errors.Errorf("cannot create symlink, result in %q not found", relativeFilePath)
	}

	if bundlePath == "" {
		// Memory only bundle
		r[relativeLinkPath] = data
		return nil
	}

	linkPath := filepath.Join(bundlePath, relativeLinkPath)
	filePath := filepath.Join(bundlePath, relativeFilePath)

	// If both paths are the same, don't create a symlink
	if linkPath == filePath {
		return nil
	}

	linkDirPath := filepath.Dir(linkPath)

	// Create the directory for the symlink if it doesn't exist
	err := os.MkdirAll(linkDirPath, 0777)
	if err != nil {
		return errors.Wrap(err, "failed to create directory")
	}

	// Ensure the file exists
	_, err = os.Stat(filePath)
	if err != nil {
		return errors.Wrap(err, "failed to stat. File may not exist")
	}

	// Do nothing if the symlink already exists
	_, err = os.Lstat(linkPath)
	if err == nil {
		return nil
	}

	// Resolve the target from the link's directory even when bundlePath is relative.
	target, err := filepath.Rel(linkDirPath, filePath)
	if err != nil {
		return errors.Wrap(err, "failed to make symlink target relative")
	}
	err = os.Symlink(target, linkPath)
	if err != nil {
		return errors.Wrap(err, "failed to create symlink")
	}

	klog.V(4).Infof("Added %q symlink of %q in bundle output", relativeLinkPath, relativeFilePath)
	// store the file name referencing the symlink to have archived
	r[relativeLinkPath] = nil

	return nil
}

// AddResult combines another results object into this collector result.
// This ensures when archiving a bundle from the result, all files are included.
// It also ensures that when operating on the results in memory (e.g preflights),
// all files are included.
func (r CollectorResult) AddResult(other CollectorResult) {
	maps.Copy(r, other)
}

// SaveResult saves the collector result to relativePath file on disk. If bundlePath is
// empty, no file is created on disk. The relativePath is always saved in the result map.
func (r CollectorResult) SaveResult(bundlePath string, relativePath string, reader io.Reader) error {
	if reader == nil {
		return nil
	}

	if bundlePath == "" {
		data, err := io.ReadAll(reader)
		if err != nil {
			return errors.Wrap(err, "failed to read data")
		}
		// Memory only bundle
		klog.V(4).Infof("Added %q to bundle output", relativePath)
		r[relativePath] = data
		return nil
	}

	r[relativePath] = nil // save the file name referencing the file on disk

	fileDir, fileName := filepath.Split(relativePath)
	outPath := filepath.Join(bundlePath, fileDir)

	if err := os.MkdirAll(outPath, 0777); err != nil {
		return errors.Wrap(err, "failed to create output file directory")
	}

	f, err := os.Create(filepath.Join(outPath, fileName))
	if err != nil {
		return errors.Wrap(err, "failed to create file")
	}
	defer f.Close()

	_, err = io.Copy(f, reader)
	if err != nil {
		return errors.Wrap(err, "failed to copy data")
	}

	fileInfo, err := f.Stat()
	if err != nil {
		return errors.Wrap(err, "failed to stat file")
	}

	klog.V(4).Infof("Added %q (%d KB) to bundle output", relativePath, fileInfo.Size()/(1024))
	return nil
}

// SaveResults walk a target directory and call SaveResult on all files retrieved from the walk.
func (r CollectorResult) SaveResults(bundlePath, relativePath, targetDir string) error {
	dirPath := path.Join(bundlePath, relativePath)
	if err := os.MkdirAll(dirPath, 0777); err != nil {
		return errors.Wrap(err, "failed to create output file directory")
	}

	err := filepath.WalkDir(targetDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return errors.Wrap(err, "error from WalkDirFunc")
		}

		if !d.IsDir() {
			file, err := os.Open(path)
			if err != nil {
				return errors.Wrap(err, fmt.Sprintf("failed to open file: %s", path))
			}
			fileBytes, err := io.ReadAll(file)
			if err != nil {
				return errors.Wrap(err, fmt.Sprintf("failed to read file: %s", path))
			}
			bundleRelativePath := filepath.Join(relativePath, strings.TrimPrefix(path, targetDir+"/"))
			err = r.SaveResult(bundlePath, bundleRelativePath, bytes.NewBuffer(fileBytes))
			if err != nil {
				return errors.Wrap(err, "error from SaveResult call")
			}
		}

		return nil
	})

	if err != nil {
		return errors.Wrap(err, "error from WalkDir call")
	}

	return nil
}

func (r CollectorResult) ReplaceResult(bundlePath string, relativePath string, reader io.Reader) error {
	if bundlePath == "" {
		data, err := io.ReadAll(reader)
		if err != nil {
			return errors.Wrap(err, "failed to read data")
		}
		// Memory only bundle
		r[relativePath] = data
		return nil
	}

	return replaceFile(filepath.Join(bundlePath, relativePath), reader, nil)
}

// replaceFile streams into a sibling file. When reader depends on the target,
// closeSource releases it after the last read and before replacement (Windows).
func replaceFile(targetPath string, reader io.Reader, closeSource func() error) error {
	targetDir := filepath.Dir(targetPath)

	// Ensure the target directory exists
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return errors.Wrap(err, "failed to create target directory")
	}

	// Create a temporary file in the same directory as the target file to prevent cross-device issues
	tmpFile, err := os.CreateTemp(targetDir, "replace-*.tmp")
	if err != nil {
		return errors.Wrap(err, "failed to create temp file")
	}
	tmpFileName := tmpFile.Name()

	// Ensure cleanup of temp file on error
	cleanupNeeded := true
	defer func() {
		if tmpFile != nil {
			// Best-effort close in defer; ignore close errors here
			_ = tmpFile.Close()
		}
		if cleanupNeeded {
			// Best-effort remove of temp file if we didn't successfully rename it
			_ = os.Remove(tmpFileName)
		}
	}()

	// Hide File.ReadFrom so bufio doesn't bypass the buffer for line-sized reads.
	w := bufio.NewWriterSize(struct{ io.Writer }{tmpFile}, 64*1024)
	if _, err = io.Copy(w, reader); err != nil {
		return errors.Wrap(err, "failed to write tmp file")
	}
	if err = w.Flush(); err != nil {
		return errors.Wrap(err, "failed to flush tmp file")
	}

	// Close the file to ensure all data is written
	if err = tmpFile.Close(); err != nil {
		return errors.Wrap(err, "failed to close tmp file")
	}
	tmpFile = nil // Prevent defer from closing again

	if closeSource != nil {
		if err := closeSource(); err != nil {
			return errors.Wrap(err, "failed to close source file")
		}
	}

	// Rename over the original directly so a failure doesn't leave a missing file.
	err = os.Rename(tmpFileName, targetPath)
	if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
		err = retryReadOnlyRename(tmpFileName, targetPath, err)
	}
	if err != nil {
		return errors.Wrap(err, "failed to rename tmp file")
	}
	// If rename succeeded, no need to clean up the temp file path
	cleanupNeeded = false

	return nil
}

// Windows rejects renaming over a read-only file. Only clear the attribute
// for a regular file, and put it back if the replacement still fails.
func retryReadOnlyRename(src, dst string, renameErr error) error {
	info, err := os.Lstat(dst)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0200 != 0 {
		return renameErr
	}
	if err := os.Chmod(dst, info.Mode()|0200); err != nil {
		return errors.Wrap(err, "failed to clear read-only attribute")
	}
	if err := os.Rename(src, dst); err != nil {
		if restoreErr := os.Chmod(dst, info.Mode()); restoreErr != nil {
			return fmt.Errorf("%w (failed to restore read-only attribute: %w)", err, restoreErr)
		}
		return err
	}
	return nil
}

func (r CollectorResult) GetReader(bundlePath string, relativePath string) (io.ReadCloser, error) {
	if r[relativePath] != nil {
		// Memory only bundle
		return io.NopCloser(bytes.NewReader(r[relativePath])), nil
	}

	if bundlePath == "" {
		return nil, errors.New("cannot create reader, bundle path is empty")
	}

	filename := filepath.Join(bundlePath, relativePath)
	f, err := os.Open(filename)
	if err != nil {
		return nil, errors.Wrap(err, "failed to open file")
	}

	return f, nil
}

func (r CollectorResult) GetWriter(bundlePath string, relativePath string) (io.Writer, error) {
	if bundlePath == "" {
		// Memory only bundle
		var b bytes.Buffer
		return &b, nil
	}

	fileDir, _ := filepath.Split(relativePath)
	outPath := filepath.Join(bundlePath, fileDir)
	if err := os.MkdirAll(outPath, 0777); err != nil {
		return nil, errors.Wrap(err, "failed to create output directory")
	}

	filename := filepath.Join(bundlePath, relativePath)
	f, err := os.Create(filename)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create file")
	}

	r[relativePath] = nil // save the the file name referencing the file on disk

	return f, nil
}

func (r CollectorResult) CloseWriter(bundlePath string, relativePath string, writer interface{}) error {
	if c, ok := writer.(io.Closer); ok {
		return errors.Wrap(c.Close(), "failed to close writer")
	}

	if buff, ok := writer.(*bytes.Buffer); ok {
		// Memory only bundle
		b := buff.Bytes()
		if b == nil {
			// nil means data is on disk, so make it an empty array
			b = []byte{}
		}
		r[relativePath] = b
		return nil
	}

	return errors.Errorf("cannot close writer of type %T", writer)
}

// ArchiveSupportBundle creates an archive of the files in the bundle directory
// Deprecated: Use better named ArchiveBundle since this method is used to archive any directory
func (r CollectorResult) ArchiveSupportBundle(bundlePath string, outputFilename string) error {
	return r.ArchiveBundle(bundlePath, outputFilename)
}

// ArchiveBundle creates an archive of the files in the bundle directory
func (r CollectorResult) ArchiveBundle(bundlePath string, outputFilename string) error {
	fileWriter, err := os.Create(outputFilename)
	if err != nil {
		return errors.Wrap(err, "failed to create output file")
	}
	defer fileWriter.Close()

	return r.WriteArchive(bundlePath, fileWriter)
}

// WriteArchive writes the compressed archive to dst, allowing callers to
// fingerprint the exact bytes written without reading a large bundle twice.
func (r CollectorResult) WriteArchive(bundlePath string, dst io.Writer) error {
	gzipWriter := gzip.NewWriter(dst)

	tarWriter := tar.NewWriter(gzipWriter)

	for relativeName := range r {
		filename := filepath.Join(bundlePath, relativeName)
		info, err := os.Lstat(filename)
		if err != nil {
			return errors.Wrap(err, "failed to stat file")
		}

		fileMode := info.Mode()
		if !(fileMode.IsRegular() || fileMode.Type() == os.ModeSymlink) {
			// support bundle can have only files or symlinks
			continue
		}

		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return errors.Wrap(err, "failed to tar file info header")
		}

		parentDirName := filepath.Dir(bundlePath) // this is to have the files inside a subdirectory
		nameInArchive, err := filepath.Rel(parentDirName, filename)
		if err != nil {
			return errors.Wrap(err, "failed to create relative file name")
		}
		// Use the relative path of the file so as to retain directory hierachy
		// Convert to forward slashes for tar archive (required for cross-platform compatibility)
		hdr.Name = filepath.ToSlash(nameInArchive)

		if fileMode.Type() == os.ModeSymlink {
			linkTarget, err := os.Readlink(filename)
			if err != nil {
				return errors.Wrap(err, "failed to get symlink target")
			}

			if !filepath.IsAbs(linkTarget) {
				linkTarget = filepath.Join(filepath.Dir(filename), linkTarget)
			}
			linkTargetInArchive, err := filepath.Rel(parentDirName, linkTarget)
			if err != nil {
				return errors.Wrap(err, "failed to create relative file name")
			}

			// Use the relative path of the link target so as to retain directory hierachy
			// i.e link -> ../../../../target.log. When untarred, the link will point to the
			// relative path of the target file on the machine where it is untarred.
			relLinkPath, err := filepath.Rel(filepath.Dir(nameInArchive), linkTargetInArchive)
			if err != nil {
				return errors.Wrap(err, "failed to create relative path of symlink target file")
			}

			// Convert to forward slashes for tar archive (required for cross-platform compatibility)
			hdr.Linkname = filepath.ToSlash(relLinkPath)
		}

		err = tarWriter.WriteHeader(hdr)
		if err != nil {
			return errors.Wrap(err, "failed to write tar header")
		}

		err = func() error {
			if fileMode.Type() == os.ModeSymlink {
				// Don't copy the symlink, just write the header which
				// will create a symlink in the tarball
				klog.V(4).Infof("Added %q symlink to bundle archive", hdr.Linkname)
				return nil
			}

			fileReader, err := os.Open(filename)
			if err != nil {
				return errors.Wrap(err, "failed to open source file")
			}
			defer fileReader.Close()

			_, err = io.Copy(tarWriter, fileReader)
			if err != nil {
				return errors.Wrap(err, "failed to copy file into archive")
			}
			klog.V(4).Infof("Added %q file to bundle archive", hdr.Name)

			return nil
		}()
		if err != nil {
			return err
		}
	}

	if err := tarWriter.Close(); err != nil {
		return errors.Wrap(err, "failed to finalize tar archive")
	}
	return gzipWriter.Close()
}

// CollectorResultFromBundle creates a CollectorResult from a bundle directory
// The bundle directory is not necessarily a support bundle, it can be any directory
// of collected files as part of other operations or files that are already on disk.
func CollectorResultFromBundle(bundleDir string) (CollectorResult, error) {
	// Check directory exists
	if _, err := os.Stat(bundleDir); os.IsNotExist(err) {
		return nil, errors.Wrap(err, "bundle directory does not exist")
	}

	// Walk the directory and add all files to the collector result
	result := make(CollectorResult)
	err := filepath.Walk(bundleDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(bundleDir, path)
		if err != nil {
			return err
		}

		result[rel] = nil
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "failed to walk bundle directory")
	}

	return result, nil
}

// TarSupportBundleDir wraps ArchiveSupportBundle for backwards compatibility
// Deprecated: Remove in a future version (v1.0)
func TarSupportBundleDir(bundlePath string, input CollectorResult, outputFilename string) error {
	// Is this used anywhere external anyway?
	return input.ArchiveBundle(bundlePath, outputFilename)
}
