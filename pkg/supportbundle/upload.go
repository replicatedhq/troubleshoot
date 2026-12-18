package supportbundle

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"k8s.io/apimachinery/pkg/util/validation"
)

const defaultUploadDomain = "replicated.app"

// UploadToReplicatedApp uploads a support bundle to the selected Replicated app service.
func UploadToReplicatedApp(bundlePath, licenseID, appSlug, uploadDomain string) error {
	// Open the bundle file
	file, err := os.Open(bundlePath)
	if err != nil {
		return errors.Wrap(err, "failed to open bundle file")
	}
	defer file.Close()

	return uploadToReplicatedApp(file, licenseID, appSlug, uploadDomain)
}

func uploadToReplicatedApp(file *os.File, licenseID, appSlug, uploadDomain string) error {
	stat, err := file.Stat()
	if err != nil {
		return errors.Wrap(err, "failed to stat file")
	}

	domain := cmp.Or(uploadDomain, defaultUploadDomain)
	uploadURL := fmt.Sprintf("https://%s/supportbundle/upload/%s", domain, url.PathEscape(appSlug))

	// Create the request
	req, err := http.NewRequest("POST", uploadURL, file)
	if err != nil {
		return errors.Wrap(err, "failed to create request")
	}

	// Set headers
	req.Header.Set("Authorization", licenseID)
	req.Header.Set("Content-Type", "application/gzip")
	req.ContentLength = stat.Size()

	// Execute the request
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return errors.Wrap(err, "failed to upload bundle")
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("upload failed with status: %d", resp.StatusCode)
	}

	return nil
}

// UploadBundleAutoDetect uses a custom domain only for an archive verified
// locally at collection time or when explicitly supplied by the caller.
func UploadBundleAutoDetect(bundlePath string, providedLicenseID, providedAppSlug, uploadDomain string) error {
	return uploadBundle(bundlePath, providedLicenseID, providedAppSlug, uploadDomain, nil)
}

// Upload verifies the destination against the current collection, without
// depending on a writable cache or trusting any collector's output file.
func (r *SupportBundleResponse) Upload(licenseID, appSlug, uploadDomain string) error {
	return uploadBundle(r.ArchivePath, licenseID, appSlug, uploadDomain, &r.uploadProof)
}

func uploadBundle(bundlePath, providedLicenseID, providedAppSlug, uploadDomain string, collected *uploadFingerprint) error {
	file, err := os.Open(bundlePath)
	if err != nil {
		return errors.Wrap(err, "failed to open bundle file")
	}
	defer file.Close()

	digest := sha256.New()
	src := io.TeeReader(file, digest)
	// Only auto-upload filters ConfigMap credentials by the requested ID or slug.
	var selector collect.LicenseSelector
	if collected != nil {
		selector = collect.LicenseSelector{LicenseID: providedLicenseID, AppSlug: providedAppSlug}
	}
	license, err := readBundleLicense(src, selector)
	if err != nil {
		return errors.Wrap(err, "failed to extract data from bundle")
	}

	licenseID := cmp.Or(providedLicenseID, license.LicenseID)
	if licenseID == "" {
		return errors.New("could not find license ID in bundle. Please provide --license-id")
	}
	appSlug := cmp.Or(providedAppSlug, license.AppSlug)
	if appSlug == "" {
		return errors.New("could not determine app slug from bundle. Please provide --app-slug")
	}

	domain := cmp.Or(uploadDomain, defaultUploadDomain)
	if uploadDomain == "" {
		// A fallback can fill in a missing flag. To use the license host, the ID
		// must match. Auto-upload with only --app-slug also requires a slug match.
		matched := licenseID == license.LicenseID && selector.Matches(license.LicenseID, license.AppSlug)
		if matched && license.Endpoint != "" {
			domain, err = licenseUploadDomain(license.Endpoint)
			if err != nil {
				return err
			}
		}
		if domain != defaultUploadDomain || (collected != nil && *collected != (uploadFingerprint{})) {
			// tar may stop before the gzip trailer. Cover every byte, then
			// rewind this same file descriptor for the upload.
			if _, err := io.Copy(io.Discard, src); err != nil {
				return errors.Wrap(err, "failed to fingerprint bundle")
			}
			proof := fingerprint(digest.Sum(nil), license)
			if (collected != nil && proof != *collected) || (collected == nil && !proof.cached()) {
				return errors.New("cannot verify the bundle's upload destination. Specify a trusted host with --upload-domain")
			}
		}
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return errors.Wrap(err, "failed to rewind bundle")
	}
	fmt.Printf("Uploading support bundle to %s...\n", domain)
	if err := uploadToReplicatedApp(file, licenseID, appSlug, domain); err != nil {
		if uploadDomain == "" && domain != defaultUploadDomain {
			return errors.Wrapf(err, "failed to upload bundle to %s (use --upload-domain to override the license domain)", domain)
		}
		return errors.Wrap(err, "failed to upload bundle")
	}

	fmt.Printf("Successfully uploaded support bundle\n")
	return nil
}

// The license contains an HTTPS origin. The CLI supplies the upload path.
func licenseUploadDomain(endpoint string) (string, error) {
	invalid := errors.New("invalid license endpoint, specify the upload host with --upload-domain")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || strings.ContainsAny(endpoint, "?#") {
		return "", invalid
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if net.ParseIP(host) != nil || len(validation.IsFullyQualifiedDomainName(nil, host)) != 0 {
		return "", invalid
	}
	if strings.Contains(u.Host, ":") {
		port, err := strconv.Atoi(u.Port())
		if err != nil || len(validation.IsValidPortNum(port)) != 0 {
			return "", invalid
		}
	}
	return u.Host, nil
}
