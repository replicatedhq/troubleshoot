package supportbundle

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/stretchr/testify/require"
)

type uploadTransport func(*http.Request) (*http.Response, error)

func (f uploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func useEmptyUploadCache(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("LocalAppData", home)
}

func TestUploadRejectsOverwrittenLicense(t *testing.T) {
	useEmptyUploadCache(t)
	const original = `{"licenseID":"bundle-id","appSlug":"my-app","endpoint":"https://updates.example.com"}`
	var verified clusterresources.License
	require.NoError(t, json.Unmarshal([]byte(original), &verified))
	dir := t.TempDir()
	require.NoError(t, collect.NewResult().SaveResult(dir, "cluster-resources/license.json", strings.NewReader(original)))
	data := collect.CollectData{
		BundlePath: dir,
		Collector: &troubleshootv1beta2.Data{
			Name: "cluster-resources/license.json",
			Data: strings.Replace(original, "updates.example.com", "other.example.com", 1),
		},
	}
	result, err := data.Collect(nil)
	require.NoError(t, err)
	bundle := filepath.Join(t.TempDir(), "bundle.tar.gz")
	response := SupportBundleResponse{ArchivePath: bundle}
	require.NoError(t, response.archive(result, dir, verified, true))
	require.True(t, response.uploadProof.cached())

	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	var requests []*http.Request
	http.DefaultTransport = uploadTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		requests = append(requests, req)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	for _, id := range []string{"", "bundle-id"} {
		require.ErrorContains(t, response.Upload(id, "", ""), "--upload-domain")
		require.ErrorContains(t, UploadBundleAutoDetect(bundle, id, "", ""), "--upload-domain")
	}
	// Using a fallback slug must still verify the original collection.
	require.ErrorContains(t, response.Upload("other-id", "", ""), "--upload-domain")
	require.Empty(t, requests)

	// A manual upload with a different ID must ignore the overwritten endpoint.
	require.NoError(t, UploadBundleAutoDetect(bundle, "other-id", "", ""))
	require.Len(t, requests, 1)
	require.Equal(t, http.MethodPost, requests[0].Method)
	require.Equal(t, "https://replicated.app/supportbundle/upload/my-app", requests[0].URL.String())
	require.Equal(t, "other-id", requests[0].Header.Get("Authorization"))
}

func TestUploadDoesNotReuseVerificationForAnotherBundle(t *testing.T) {
	useEmptyUploadCache(t)
	license := clusterresources.License{LicenseID: "bundle-id", AppSlug: "my-app", Endpoint: "https://updates.example.com"}
	raw, err := json.Marshal(license)
	require.NoError(t, err)
	dir := t.TempDir()
	result := collect.NewResult()
	require.NoError(t, result.SaveResult(dir, "cluster-resources/license.json", strings.NewReader(string(raw))))
	response := SupportBundleResponse{ArchivePath: filepath.Join(t.TempDir(), "bundle.tar.gz")}
	require.NoError(t, response.archive(result, dir, license, true))
	require.True(t, response.uploadProof.cached())

	// Repack the same metadata with a different payload at the original path.
	require.NoError(t, result.SaveResult(dir, "extra.txt", strings.NewReader("changed")))
	require.NoError(t, result.ArchiveBundle(dir, response.ArchivePath))
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = uploadTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		t.Errorf("unexpected upload to %s", req.URL.Host)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	require.ErrorContains(t, response.Upload("", "", ""), "--upload-domain")
	require.ErrorContains(t, UploadBundleAutoDetect(response.ArchivePath, "", "", ""), "--upload-domain")
}

func TestAutoUploadConfigMapSelection(t *testing.T) {
	const firstID = "firstLicenseIDAAAAAAAAAA"
	const secondID = "secondLicenseIDAAAAAAAAAA"
	bundle := makeBundleTarGz(t, []struct{ name, content string }{
		{"bundle/cluster-resources/configmaps/first.json", `{"licenseID":"` + firstID + `"}`},
		{"bundle/cluster-resources/configmaps/second.json", `{"licenseID":"` + secondID + `"}`},
	})
	response := SupportBundleResponse{ArchivePath: bundle}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	var uploads []string
	http.DefaultTransport = uploadTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		uploads = append(uploads, req.Header.Get("Authorization")+" "+req.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	require.ErrorContains(t, response.Upload("", "unknown", ""), "--license-id")
	require.ErrorContains(t, response.Upload("unknown", "", ""), "--app-slug")
	require.Empty(t, uploads)

	require.NoError(t, response.Upload("", "second", ""))
	require.NoError(t, response.Upload(secondID, "", ""))
	require.NoError(t, response.Upload("", "", ""))
	// A saved archive still supports overriding just the slug.
	require.NoError(t, UploadBundleAutoDetect(bundle, "", "override", ""))
	require.Equal(t, []string{
		secondID + " https://replicated.app/supportbundle/upload/second",
		secondID + " https://replicated.app/supportbundle/upload/second",
		firstID + " https://replicated.app/supportbundle/upload/first",
		firstID + " https://replicated.app/supportbundle/upload/override",
	}, uploads)
}

func TestUploadBundleAutoDetect(t *testing.T) {
	const (
		vendor = `{"licenseID":"bundle-id","appSlug":"my-app","endpoint":"https://updates.example.com:8443/"}`
		legacy = `{"licenseID":"bundle-id","appSlug":"my-app"}`
		bad    = `{"licenseID":"bundle-id","appSlug":"my-app","endpoint":"http://insecure.example.com"}`
	)
	for _, tt := range []struct {
		name, metadata, licenseID, appSlug, override string
		wantDomain, wantID, wantSlug, wantErr        string
		status                                       int
		verified, auto                               bool
	}{
		{
			name: "saved bundle with local fingerprint", metadata: vendor, verified: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "auto-upload without cache", metadata: vendor, verified: true, auto: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "auto-upload with matching ID", metadata: vendor, licenseID: "bundle-id", verified: true, auto: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "auto-upload with matching slug", metadata: vendor, appSlug: "my-app", verified: true, auto: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name:     "auto-upload with matching ID and explicit slug",
			metadata: vendor, licenseID: "bundle-id", appSlug: "override", verified: true, auto: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "override",
		},
		{
			name:     "auto-upload with unknown ID uses fallback slug and default host",
			metadata: vendor, licenseID: "other-id", verified: true, auto: true,
			wantDomain: "replicated.app", wantID: "other-id", wantSlug: "my-app",
		},
		{
			name:     "auto-upload slug match cannot direct a different ID to the license host",
			metadata: vendor, licenseID: "other-id", appSlug: "my-app", verified: true, auto: true,
			wantDomain: "replicated.app", wantID: "other-id", wantSlug: "my-app",
		},
		{
			name:     "auto-upload with unknown slug uses fallback ID and default host",
			metadata: vendor, appSlug: "other-app", verified: true, auto: true,
			wantDomain: "replicated.app", wantID: "bundle-id", wantSlug: "other-app",
		},
		{
			name:     "auto-upload honors explicit host with fallback slug",
			metadata: vendor, licenseID: "other-id", override: "allowed.example.com", verified: true, auto: true,
			wantDomain: "allowed.example.com", wantID: "other-id", wantSlug: "my-app",
		},
		{name: "unsigned metadata", metadata: vendor, wantErr: "--upload-domain"},
		{name: "matching ID does not authorize the host", metadata: vendor, licenseID: "bundle-id", wantErr: "--upload-domain"},
		{name: "auto-upload without verified license", metadata: vendor, auto: true, wantErr: "--upload-domain"},
		{
			name: "explicit trusted host without cache", metadata: vendor, override: "allowed.example.com",
			wantDomain: "allowed.example.com", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "flag overrides license", metadata: vendor, override: "replicated.app",
			wantDomain: "replicated.app", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "no retry on another host", metadata: vendor, status: http.StatusServiceUnavailable, verified: true, auto: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app", wantErr: "--upload-domain",
		},
		{
			name: "flag overrides invalid endpoint", metadata: bad, override: "other.example.com",
			wantDomain: "other.example.com", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "legacy bundle", metadata: legacy,
			wantDomain: "replicated.app", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "default service needs no cache", metadata: `{"licenseID":"bundle-id","appSlug":"my-app","endpoint":"https://replicated.app"}`,
			wantDomain: "replicated.app", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "different credential ignores archive host", metadata: vendor, licenseID: "other-id",
			wantDomain: "replicated.app", wantID: "other-id", wantSlug: "my-app",
		},
		{
			name: "matching credential and explicit slug", metadata: vendor, licenseID: "bundle-id", appSlug: "override", verified: true,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "override",
		},
		{
			name: "no license with explicit credentials", licenseID: "manual-id", appSlug: "explicit-app",
			wantDomain: "replicated.app", wantID: "manual-id", wantSlug: "explicit-app",
		},
		{name: "invalid endpoint", metadata: bad, wantErr: "--upload-domain"},
		{name: "missing license", wantErr: "--license-id"},
		{name: "missing slug", licenseID: "manual-id", wantErr: "--app-slug"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useEmptyUploadCache(t)
			dir := t.TempDir()
			result := collect.NewResult()
			require.NoError(t, result.SaveResult(dir, "cluster-resources/license.json", strings.NewReader(tt.metadata)))
			bundle := filepath.Join(t.TempDir(), "bundle.tar.gz")
			response := SupportBundleResponse{ArchivePath: bundle}
			var license clusterresources.License
			if tt.verified {
				require.NoError(t, json.Unmarshal([]byte(vendor), &license))
			}
			require.NoError(t, response.archive(result, dir, license, true))
			if tt.auto {
				useEmptyUploadCache(t)
			}
			wantBody, err := os.ReadFile(bundle)
			require.NoError(t, err)
			previous := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = previous })
			requests := 0
			http.DefaultTransport = uploadTransport(func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				requests++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "https://"+tt.wantDomain+"/supportbundle/upload/"+tt.wantSlug, req.URL.String())
				require.Equal(t, tt.wantID, req.Header.Get("Authorization"))
				require.Equal(t, "application/gzip", req.Header.Get("Content-Type"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, wantBody, body)
				status := tt.status
				if status == 0 {
					status = http.StatusOK
				}
				return &http.Response{StatusCode: status, Body: http.NoBody}, nil
			})

			if tt.auto {
				err = response.Upload(tt.licenseID, tt.appSlug, tt.override)
			} else {
				err = UploadBundleAutoDetect(bundle, tt.licenseID, tt.appSlug, tt.override)
			}
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				if tt.status != 0 {
					require.ErrorContains(t, err, tt.wantDomain)
				}
			} else {
				require.NoError(t, err)
			}
			if tt.wantDomain == "" {
				require.Zero(t, requests)
			} else {
				require.Equal(t, 1, requests)
			}
		})
	}
}

func TestLicenseUploadDomain(t *testing.T) {
	domain, err := licenseUploadDomain("https://updates.example.com")
	require.NoError(t, err)
	require.Equal(t, "updates.example.com", domain)

	for _, invalid := range []string{
		"updates.example.com", "http://updates.example.com", "https://",
		"https://user@updates.example.com", "https://updates.example.com/path",
		"https://updates.example.com?query", "https://updates.example.com#fragment",
		"https://127.0.0.1", "https://localhost", "https://updates.example.com:65536",
		"https://updates.example.com:", "https://updates.example.com:invalid",
	} {
		_, err := licenseUploadDomain(invalid)
		require.ErrorContains(t, err, "--upload-domain", invalid)
	}
}
