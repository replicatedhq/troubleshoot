package analyzer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadAndExtractSupportBundle(t *testing.T) {
	tests := []struct {
		name      string
		bundleURL string
		wantErr   bool
	}{
		{
			name:      "extract a bundle from a local file path",
			bundleURL: filepath.Join(testutils.FileDir(), "../../testdata/supportbundle/support-bundle.tar.gz"),
			wantErr:   false,
		},
		{
			name:      "extract a bundle from a non-existent file path",
			bundleURL: "/home/someone/gibberish",
			wantErr:   true,
		},
		{
			name:      "extract an invalid support bundle which has no version file",
			bundleURL: filepath.Join(testutils.FileDir(), "../../testdata/supportbundle/missing-version.tar.gz"),
			wantErr:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir, bundleDir, err := DownloadAndExtractSupportBundle(tt.bundleURL)
			defer os.RemoveAll(tmpDir) // clean up. Ignore error

			if err == nil {
				assert.DirExists(t, bundleDir)
				assert.FileExists(t, filepath.Join(bundleDir, "version.yaml"))
			} else {
				assert.Equal(t, "", tmpDir)
				assert.Equal(t, "", bundleDir)
			}
		})
	}
}

func TestDownloadAndExtractSupportBundleRemoteHTTP(t *testing.T) {
	// Remote bundle URLs download through the go-getter client. Serve the
	// support bundle fixture over HTTP so that path is covered by unit
	// tests instead of depending on CI alone.
	fixture := filepath.Join(testutils.FileDir(), "../../testdata/supportbundle/support-bundle.tar.gz")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, fixture)
	}))
	t.Cleanup(srv.Close)

	tmpDir, bundleDir, err := DownloadAndExtractSupportBundle(srv.URL + "/support-bundle.tar.gz")
	defer os.RemoveAll(tmpDir) // clean up. Ignore error

	require.NoError(t, err)
	assert.DirExists(t, bundleDir)
	assert.FileExists(t, filepath.Join(bundleDir, "version.yaml"))
}

func TestDownloadAndExtractSupportBundleUnsupportedScheme(t *testing.T) {
	// go-getter v2 dropped the GCS and S3 getters that v1 registered by
	// default; those schemes must fail with an explicit error.
	tests := []struct {
		name      string
		bundleURL string
		wantErr   string
	}{
		{
			name:      "gcs scheme is rejected with an explicit error",
			bundleURL: "gcs://bucket/support-bundle.tar.gz",
			wantErr:   `unsupported bundle URL scheme "gcs"`,
		},
		{
			name:      "s3 scheme is rejected with an explicit error",
			bundleURL: "s3://bucket/support-bundle.tar.gz",
			wantErr:   `unsupported bundle URL scheme "s3"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir, bundleDir, err := DownloadAndExtractSupportBundle(tt.bundleURL)
			defer os.RemoveAll(tmpDir) // clean up. Ignore error

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, "", tmpDir)
			assert.Equal(t, "", bundleDir)
		})
	}
}
