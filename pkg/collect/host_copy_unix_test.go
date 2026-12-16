//go:build unix

package collect

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectHostCopy_Collect_WithPipeSymlink_IgnoresUnknownFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "test-dir")
	targetDir := filepath.Join(t.TempDir(), "test-dir2")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.MkdirAll(targetDir, 0755))
	require.NoError(t, syscall.Mkfifo(filepath.Join(targetDir, "my.fifo"), 0666))
	require.NoError(t, os.Symlink(targetDir, filepath.Join(dir, "symlink-dir")))

	c := &CollectHostCopy{
		hostCollector: &troubleshootv1beta2.HostCopy{
			Path: dir,
		},
	}
	got, err := c.Collect(nil)
	require.NoError(t, err)
	testutils.LogJSON(t, got)
}

func TestCollectHostCopy_Collect_WithPipe_IgnoresUnknownFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "test-dir")
	testutils.CreateTestFile(t, filepath.Join(dir, "some.txt"))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "my.fifo"), 0666))

	c := &CollectHostCopy{
		hostCollector: &troubleshootv1beta2.HostCopy{
			Path: dir,
		},
	}
	got, err := c.Collect(nil)
	require.NoError(t, err)
	testutils.LogJSON(t, got)

	assert.Len(t, got, 1)
	assert.Contains(t, got, "host-collectors/copy/test-dir/some.txt")
}
