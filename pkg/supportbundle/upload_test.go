package supportbundle

import (
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

type uploadTransport func(*http.Request) (*http.Response, error)

func (f uploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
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
	}{
		{
			name: "license endpoint", metadata: vendor,
			wantDomain: "updates.example.com:8443", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "flag overrides license", metadata: vendor, override: "replicated.app",
			wantDomain: "replicated.app", wantID: "bundle-id", wantSlug: "my-app",
		},
		{
			name: "no retry on another host", metadata: vendor, status: http.StatusServiceUnavailable,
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
			name: "different credential ignores archive host", metadata: vendor, licenseID: "other-id",
			wantDomain: "replicated.app", wantID: "other-id", wantSlug: "my-app",
		},
		{
			name: "matching credential and explicit slug", metadata: vendor, licenseID: "bundle-id", appSlug: "override",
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
			bundle := makeBundleTarGz(t, []struct{ name, content string }{
				{"bundle/cluster-resources/license.json", tt.metadata},
			})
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

			err = UploadBundleAutoDetect(bundle, tt.licenseID, tt.appSlug, tt.override)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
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
