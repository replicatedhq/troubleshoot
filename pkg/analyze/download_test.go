package analyzer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tarEntry describes one entry to write into an in-memory bundle archive.
type tarEntry struct {
	name     string
	typeflag byte
	linkname string
	content  string
}

// makeTarGz builds a gzipped tar archive in memory from the given entries.
func makeTarGz(t *testing.T, entries []tarEntry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     0o755,
		}
		switch e.typeflag {
		case tar.TypeReg:
			hdr.Mode = 0o644
			hdr.Size = int64(len(e.content))
		case tar.TypeSymlink:
			hdr.Linkname = e.linkname
		}
		require.NoError(t, tw.WriteHeader(hdr))
		if e.typeflag == tar.TypeReg {
			_, err := tw.Write([]byte(e.content))
			require.NoError(t, err)
		}
	}

	require.NoError(t, tw.Close())
	require.NoError(t, gw.Close())
	return &buf
}

func TestExtractTroubleshootBundle(t *testing.T) {
	tests := []struct {
		name    string
		entries []tarEntry
		wantErr bool
		// verify runs after a successful extraction
		verify func(t *testing.T, destDir string)
	}{
		{
			name: "regular file within destination succeeds",
			entries: []tarEntry{
				{name: "bundle/file.txt", typeflag: tar.TypeReg, content: "hello"},
			},
			verify: func(t *testing.T, destDir string) {
				assert.FileExists(t, filepath.Join(destDir, "bundle", "file.txt"))
			},
		},
		{
			name: "directory within destination succeeds",
			entries: []tarEntry{
				{name: "bundle/subdir", typeflag: tar.TypeDir},
			},
			verify: func(t *testing.T, destDir string) {
				assert.DirExists(t, filepath.Join(destDir, "bundle", "subdir"))
			},
		},
		{
			name: "path traversal regular file is rejected",
			entries: []tarEntry{
				{name: "../outside.txt", typeflag: tar.TypeReg, content: "escape"},
			},
			wantErr: true,
		},
		{
			name: "path traversal directory is rejected",
			entries: []tarEntry{
				{name: "../outside-dir", typeflag: tar.TypeDir},
			},
			wantErr: true,
		},
		{
			name: "symlink with in-root target succeeds",
			entries: []tarEntry{
				{name: "bundle/target.txt", typeflag: tar.TypeReg, content: "data"},
				{name: "bundle/link.txt", typeflag: tar.TypeSymlink, linkname: "target.txt"},
			},
			verify: func(t *testing.T, destDir string) {
				link := filepath.Join(destDir, "bundle", "link.txt")
				fi, err := os.Lstat(link)
				require.NoError(t, err)
				assert.NotZero(t, fi.Mode()&os.ModeSymlink)
			},
		},
		{
			name: "symlink escaping the destination is rejected",
			entries: []tarEntry{
				{name: "bundle/evil-link", typeflag: tar.TypeSymlink, linkname: "../../outside-target"},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			destDir := t.TempDir()
			err := ExtractTroubleshootBundle(makeTarGz(t, tt.entries), destDir)

			if tt.wantErr {
				require.Error(t, err)
				// Nothing from the offending entry may exist outside destDir.
				parent := filepath.Dir(destDir)
				assert.NoFileExists(t, filepath.Join(parent, "outside.txt"))
				assert.NoDirExists(t, filepath.Join(parent, "outside-dir"))
				return
			}
			require.NoError(t, err)
			if tt.verify != nil {
				tt.verify(t, destDir)
			}
		})
	}
}

// TestExtractTroubleshootBundleSiblingPrefix ensures the containment check is
// separator-aware: an entry resolving to a sibling directory that merely shares
// the destination's string prefix (e.g. destination "/tmp/bundle" and entry
// resolving to "/tmp/bundle-escape") must be rejected.
func TestExtractTroubleshootBundleSiblingPrefix(t *testing.T) {
	parent := t.TempDir()
	destDir := filepath.Join(parent, "bundle")
	require.NoError(t, os.Mkdir(destDir, 0o755))

	archive := makeTarGz(t, []tarEntry{
		{name: "../bundle-escape/file.txt", typeflag: tar.TypeReg, content: "escape"},
	})

	err := ExtractTroubleshootBundle(archive, destDir)
	require.Error(t, err)
	assert.NoDirExists(t, filepath.Join(parent, "bundle-escape"))
}

func TestExtractTroubleshootBundleLinkBeforeTarget(t *testing.T) {
	destDir := t.TempDir()
	archive := makeTarGz(t, []tarEntry{
		{name: "bundle/aliases/log.txt", typeflag: tar.TypeSymlink, linkname: "../logs/current.txt"},
		{name: "bundle/logs/current.txt", typeflag: tar.TypeReg, content: "log contents"},
	})

	require.NoError(t, ExtractTroubleshootBundle(archive, destDir))
	linkPath := filepath.Join(destDir, "bundle", "aliases", "log.txt")
	target, err := os.Readlink(linkPath)
	require.NoError(t, err)
	require.Equal(t, filepath.Join("..", "logs", "current.txt"), target)
	contents, err := os.ReadFile(linkPath)
	require.NoError(t, err)
	require.Equal(t, "log contents", string(contents))

	bundleDir := filepath.Join(destDir, "bundle")
	result, err := collect.CollectorResultFromBundle(bundleDir)
	require.NoError(t, err)
	repackedPath := filepath.Join(t.TempDir(), "bundle.tar.gz")
	require.NoError(t, result.ArchiveBundle(bundleDir, repackedPath))

	repacked, err := os.Open(repackedPath)
	require.NoError(t, err)
	defer repacked.Close()
	secondDest := t.TempDir()
	require.NoError(t, ExtractTroubleshootBundle(repacked, secondDest))
	target, err = os.Readlink(filepath.Join(secondDest, "bundle", "aliases", "log.txt"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join("..", "logs", "current.txt"), target)
	contents, err = os.ReadFile(filepath.Join(secondDest, "bundle", "aliases", "log.txt"))
	require.NoError(t, err)
	require.Equal(t, "log contents", string(contents))
}

func TestExtractTroubleshootBundleDestinationPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not use Unix directory permission bits")
	}

	base := t.TempDir()
	// Use the same umask as extraction without changing it for other tests.
	reference := filepath.Join(base, "reference")
	require.NoError(t, os.Mkdir(reference, 0755))
	parentInfo, err := os.Stat(reference)
	require.NoError(t, err)

	cache := filepath.Join(base, "cache")
	parent := filepath.Join(cache, "job")
	dest := filepath.Join(parent, "bundle")
	entries := []tarEntry{{name: "events.log", typeflag: tar.TypeReg, content: "event"}}
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, entries), dest+string(filepath.Separator)))
	for _, dir := range []string{cache, parent} {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, parentInfo.Mode().Perm(), info.Mode().Perm(), dir)
	}
	info, err := os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())

	// A caller that supplies an existing directory controls its permissions.
	require.NoError(t, os.Chmod(parent, 0700))
	require.NoError(t, os.Chmod(dest, 0750))
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, entries), dest))
	info, err = os.Stat(parent)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	info, err = os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0750), info.Mode().Perm())

	// The parent-creation step must not create the root through a ".." path.
	other := filepath.Join(base, "other")
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, nil), other+"/../other"))
	info, err = os.Stat(other)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
}

func TestExtractTroubleshootBundleParentThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows normalizes parent components before resolving symlinks")
	}
	base := t.TempDir()
	realDir := filepath.Join(base, "real", "child")
	require.NoError(t, os.MkdirAll(realDir, 0700))
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(realDir, link))
	// Leave ".." for the filesystem to resolve after following the link.
	dest := link + filepath.FromSlash("/../cache/bundle")
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, nil), dest))
	require.DirExists(t, filepath.Join(base, "real", "cache", "bundle"))
	require.NoDirExists(t, filepath.Join(base, "cache"))

	// Walking back out of a missing directory can reach an existing link.
	dest = base + "/missing/../link/../jobs/bundle"
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, nil), dest))
	jobs := filepath.Join(base, "real", "jobs")
	require.DirExists(t, filepath.Join(jobs, "bundle"))
	require.NoDirExists(t, filepath.Join(base, "jobs"))
	info, err := os.Stat(jobs)
	require.NoError(t, err)
	parent, err := os.Stat(filepath.Join(base, "real", "cache"))
	require.NoError(t, err)
	require.Equal(t, parent.Mode().Perm(), info.Mode().Perm())
}

func TestExtractTroubleshootBundleCanRetry(t *testing.T) {
	destDir := t.TempDir()
	entries := []tarEntry{
		{name: "current.txt", typeflag: tar.TypeSymlink, linkname: "notes.txt"},
		{name: "notes.txt", typeflag: tar.TypeReg, content: "first extraction"},
	}
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, entries), destDir))

	name := filepath.Join(destDir, "notes.txt")
	snapshot := filepath.Join(destDir, "snapshot.txt")
	require.NoError(t, os.Link(name, snapshot))
	entries[1].content = "updated"
	require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, entries), destDir))

	contents, err := os.ReadFile(filepath.Join(destDir, "current.txt"))
	require.NoError(t, err)
	require.Equal(t, "updated", string(contents))
	contents, err = os.ReadFile(snapshot)
	require.NoError(t, err)
	require.Equal(t, "first extraction", string(contents))
}

func TestRelativeBundleSymlinkRoundTrip(t *testing.T) {
	t.Chdir(t.TempDir())
	result := collect.NewResult()
	require.NoError(t, result.SaveResult("bundle", "logs/events.log", bytes.NewBufferString("example event")))
	require.NoError(t, result.SymLinkResult("bundle", "aliases/latest.log", "logs/events.log"))
	require.NoError(t, result.ArchiveBundle("bundle", "bundle.tar.gz"))

	archive, err := os.Open("bundle.tar.gz")
	require.NoError(t, err)
	defer archive.Close()
	dest := t.TempDir()
	require.NoError(t, ExtractTroubleshootBundle(archive, dest))
	for _, dir := range []string{"bundle", filepath.Join(dest, "bundle")} {
		link := filepath.Join(dir, "aliases", "latest.log")
		contents, err := os.ReadFile(link)
		require.NoError(t, err)
		require.Equal(t, "example event", string(contents))
	}
}

func TestExtractTroubleshootBundleDirectoryAliasMembers(t *testing.T) {
	for _, order := range []string{"link first", "link last"} {
		t.Run(order, func(t *testing.T) {
			entries := []tarEntry{
				{name: "bundle/logs", typeflag: tar.TypeDir},
				{name: "bundle/current", typeflag: tar.TypeSymlink, linkname: "logs"},
				{name: "bundle/current/events.log", typeflag: tar.TypeReg, content: "event"},
				{name: "bundle/current/old", typeflag: tar.TypeDir},
				{name: "bundle/current/old/previous.log", typeflag: tar.TypeReg, content: "previous"},
			}
			if order == "link last" {
				entries = append(entries[2:], entries[:2]...)
			}
			dest := t.TempDir()
			require.NoError(t, ExtractTroubleshootBundle(makeTarGz(t, entries), dest))
			target, err := os.Readlink(filepath.Join(dest, "bundle", "current"))
			require.NoError(t, err)
			require.Equal(t, "logs", target)
			for name, want := range map[string]string{"events.log": "event", "old/previous.log": "previous"} {
				data, err := os.ReadFile(filepath.Join(dest, "bundle", "logs", name))
				require.NoError(t, err)
				require.Equal(t, want, string(data))
			}
		})
	}
}

func TestExtractTroubleshootBundleNestedDirectoryAliases(t *testing.T) {
	dest := t.TempDir()
	archive := makeTarGz(t, []tarEntry{
		{name: "latest/old/notes.txt", typeflag: tar.TypeReg, content: "notes"},
		{name: "current/old", typeflag: tar.TypeSymlink, linkname: "../previous"},
		{name: "latest", typeflag: tar.TypeSymlink, linkname: "current"},
		{name: "current", typeflag: tar.TypeSymlink, linkname: "logs/live"},
	})
	require.NoError(t, ExtractTroubleshootBundle(archive, dest))
	for _, file := range []string{"latest/old/notes.txt", "logs/previous/notes.txt"} {
		contents, err := os.ReadFile(filepath.Join(dest, file))
		require.NoError(t, err)
		require.Equal(t, "notes", string(contents))
	}
}

func TestExtractTroubleshootBundleAliasCycleCleansUp(t *testing.T) {
	dest := t.TempDir()
	archive := makeTarGz(t, []tarEntry{
		{name: "current/events.log", typeflag: tar.TypeReg, content: "event"},
		{name: "current", typeflag: tar.TypeSymlink, linkname: "latest"},
		{name: "latest", typeflag: tar.TypeSymlink, linkname: "current"},
	})
	require.Error(t, ExtractTroubleshootBundle(archive, dest))
	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestExtractTroubleshootBundlePreservesInBoundsAliases(t *testing.T) {
	destDir := t.TempDir()
	archive := makeTarGz(t, []tarEntry{
		{name: "alias.txt", typeflag: tar.TypeSymlink, linkname: "current/notes.txt"},
		{name: "current", typeflag: tar.TypeSymlink, linkname: "logs"},
		{name: "pending.txt", typeflag: tar.TypeSymlink, linkname: "logs/pending.txt"},
		{name: "logs", typeflag: tar.TypeDir},
		{name: "logs/notes.txt", typeflag: tar.TypeReg, content: "log contents"},
	})
	require.NoError(t, ExtractTroubleshootBundle(archive, destDir))

	contents, err := os.ReadFile(filepath.Join(destDir, "alias.txt"))
	require.NoError(t, err)
	require.Equal(t, "log contents", string(contents))
	current, err := os.Stat(filepath.Join(destDir, "current"))
	require.NoError(t, err)
	require.True(t, current.IsDir())
	pending, err := os.Readlink(filepath.Join(destDir, "pending.txt"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join("logs", "pending.txt"), pending)
	_, err = os.Stat(filepath.Join(destDir, "pending.txt"))
	require.ErrorIs(t, err, os.ErrNotExist)

	t.Setenv(collect.MaxConcurrentRedactorsEnvVar, "1")
	result, err := collect.CollectorResultFromBundle(destDir)
	require.NoError(t, err)
	redactors := []*troubleshootv1beta2.Redact{{
		Removals: troubleshootv1beta2.Removals{Values: []string{"contents"}},
	}}
	require.NoError(t, collect.RedactResult(destDir, result, redactors))
	contents, err = os.ReadFile(filepath.Join(destDir, "alias.txt"))
	require.NoError(t, err)
	require.Contains(t, string(contents), "log ")
	require.NotContains(t, string(contents), "contents")
	target, err := os.Readlink(filepath.Join(destDir, "alias.txt"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join("current", "notes.txt"), target)
	target, err = os.Readlink(filepath.Join(destDir, "current"))
	require.NoError(t, err)
	require.Equal(t, "logs", target)
}

func TestBundleAliasTargetRejectsAbsoluteArchiveTarget(t *testing.T) {
	_, err := bundleAliasTarget("current.txt", "/bundle/notes.txt")
	require.ErrorContains(t, err, "target must be a relative archive path")
}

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
