package supportbundle

import (
	"cmp"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/errors"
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

// UploadBundleAutoDetect uses the bundle's license for any upload options the caller omitted.
func UploadBundleAutoDetect(bundlePath string, providedLicenseID, providedAppSlug, uploadDomain string) error {
	license, err := extractBundleLicense(bundlePath)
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

	// An archive must never direct a different, caller-supplied credential
	// to its own host. Preserve the original destination for that case.
	domain := cmp.Or(uploadDomain, defaultUploadDomain)
	if uploadDomain == "" && license.Endpoint != "" && licenseID == license.LicenseID {
		domain, err = licenseUploadDomain(license.Endpoint)
		if err != nil {
			return err
		}
	}

	fmt.Printf("Uploading support bundle to %s...\n", domain)
	if err := UploadToReplicatedApp(bundlePath, licenseID, appSlug, domain); err != nil {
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
