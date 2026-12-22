package supportbundle

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"k8s.io/klog/v2"
)

// The license signature contains the full customer license. Keep it out of
// the archive. Instead, bind the exact archive bytes to the metadata verified
// by the cluster resources collector, independently of files in the bundle.
type uploadFingerprint [sha256.Size]byte

func fingerprint(archiveHash []byte, license clusterresources.License) uploadFingerprint {
	metadata, _ := json.Marshal(license) // Only string fields.
	return sha256.Sum256(append(archiveHash, metadata...))
}

func (r *SupportBundleResponse) archive(result collect.CollectorResult, dir string, license clusterresources.License, fromCLI bool) error {
	domain, err := licenseUploadDomain(license.Endpoint)
	if err != nil || domain == defaultUploadDomain {
		return result.ArchiveBundle(dir, r.ArchivePath)
	}

	file, err := os.Create(r.ArchivePath)
	if err != nil {
		return err
	}
	digest := sha256.New()
	err = result.WriteArchive(dir, io.MultiWriter(file, digest))
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	r.uploadProof = fingerprint(digest.Sum(nil), license)
	if fromCLI {
		// Auto-upload uses the in-memory proof even on a read-only filesystem.
		if err := r.uploadProof.save(); err != nil {
			klog.Warning("Could not cache the verified upload destination. For a later upload, specify --upload-domain.")
		}
	}
	return nil
}

// Only an empty marker named by the fingerprint persists. No license data,
// hostname or signing key is written to the user's cache.
func (f uploadFingerprint) path() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "troubleshoot", "verified-uploads", fmt.Sprintf("%x", f)), nil
}

func (f uploadFingerprint) save() error {
	path, err := f.path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func (f uploadFingerprint) cached() bool {
	path, err := f.path()
	if err != nil {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() == 0
}
