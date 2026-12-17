package collect

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/stretchr/testify/require"
)

func TestRedactResultDiskAndMemory(t *testing.T) {
	for _, storage := range []string{"disk", "memory"} {
		t.Run(storage, func(t *testing.T) {
			redact.ResetRedactionList()
			t.Cleanup(redact.ResetRedactionList)
			t.Setenv(MaxConcurrentRedactorsEnvVar, "4")
			dir := ""
			if storage == "disk" {
				dir = t.TempDir()
			}
			input := NewResult()
			for i := range 20 {
				require.NoError(t, input.SaveResult(dir, fmt.Sprintf("logs/%d.log", i), strings.NewReader("password=abcdef;\ncustom")))
			}
			require.NoError(t, input.SaveResult(dir, "empty", strings.NewReader("")))
			require.NoError(t, RedactResult(dir, input, []*troubleshootv1beta2.Redact{{
				FileSelector: troubleshootv1beta2.FileSelector{File: "logs/*.log"},
				Removals:     troubleshootv1beta2.Removals{Values: []string{"custom"}},
			}}))
			for file, data := range input {
				if storage == "disk" {
					require.Nil(t, data)
				} else {
					require.NotNil(t, data)
				}
				r, err := input.GetReader(dir, file)
				require.NoError(t, err)
				got, err := io.ReadAll(r)
				require.NoError(t, err)
				require.NoError(t, r.Close())
				if file == "empty" {
					require.Empty(t, got)
					continue
				}
				require.Equal(t, "password=***HIDDEN***;\n***HIDDEN***", string(got))
				require.Len(t, redact.GetRedactionList().ByFile[file], 2)
			}
		})
	}
}

func TestRedactResultPartialMemoryFailure(t *testing.T) {
	redact.ResetRedactionList()
	t.Cleanup(redact.ResetRedactionList)
	input := CollectorResult{
		"good.log": []byte("password=original;"),
		"bad.log":  bytes.Repeat([]byte{'x'}, constants.SCANNER_MAX_SIZE+1),
	}
	err := RedactResult("", input, nil)
	require.ErrorIs(t, err, bufio.ErrTooLong)
	require.ErrorContains(t, err, "bad.log")
	require.Len(t, redact.GetRedactionList().ByFile["good.log"], 1)
	require.Equal(t, "password=***HIDDEN***;", string(input["good.log"]))
}

func TestReplaceFilePreservesOriginalOnFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	failure := errors.New("interrupted")
	for _, stage := range []string{"read", "close"} {
		t.Run(stage, func(t *testing.T) {
			var src io.Reader = strings.NewReader(strings.Repeat("x", 128*1024))
			if stage == "read" {
				src = io.MultiReader(src, iotest.ErrReader(failure))
			}
			closed := false
			err := replaceFile(target, src, func() error {
				closed = true
				return failure
			})
			require.ErrorIs(t, err, failure)
			require.Equal(t, stage == "close", closed)
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "original", string(got))
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

func TestRedactResultReadOnlyFile(t *testing.T) {
	redact.ResetRedactionList()
	t.Cleanup(redact.ResetRedactionList)
	dir := t.TempDir()
	input := NewResult()
	require.NoError(t, input.SaveResult(dir, "app.log", strings.NewReader("password=original;")))
	target := filepath.Join(dir, "app.log")
	require.NoError(t, os.Chmod(target, 0444))

	require.NoError(t, RedactResult(dir, input, nil))
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "password=***HIDDEN***;", string(got))
}

func TestRetryReadOnlyRenameRestoresOriginalOnFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.log")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0444))
	before, err := os.Lstat(target)
	require.NoError(t, err)

	// Exercise the Windows retry on every platform. A missing source forces
	// the second rename to fail after the read-only attribute is cleared.
	err = retryReadOnlyRename(filepath.Join(dir, "missing.tmp"), target, os.ErrPermission)
	require.ErrorIs(t, err, os.ErrNotExist)
	after, err := os.Lstat(target)
	require.NoError(t, err)
	require.Equal(t, before.Mode(), after.Mode())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
}

func TestRedactResultOversizedLine(t *testing.T) {
	dir := t.TempDir()
	input := NewResult()
	data := strings.Repeat("plain log\n", 10000) + strings.Repeat("x", constants.SCANNER_MAX_SIZE+1)
	require.NoError(t, input.SaveResult(dir, "app.log", strings.NewReader(data)))
	require.ErrorIs(t, RedactResult(dir, input, nil), bufio.ErrTooLong)
	got, err := os.ReadFile(filepath.Join(dir, "app.log"))
	require.NoError(t, err)
	require.True(t, bytes.Equal(got, []byte(data)))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestRedactResultSymlinkTargetOnce(t *testing.T) {
	redact.ResetRedactionList()
	t.Cleanup(redact.ResetRedactionList)
	dir := t.TempDir()
	input := NewResult()
	require.NoError(t, input.SaveResult(dir, "app.json", strings.NewReader("password=original;")))
	if err := input.SymLinkResult(dir, "app.yaml", "app.json"); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	require.NoError(t, RedactResult(dir, input, nil))
	got, err := os.ReadFile(filepath.Join(dir, "app.yaml"))
	require.NoError(t, err)
	require.Equal(t, "password=***HIDDEN***;", string(got))
	require.Len(t, redact.GetRedactionList().ByFile["app.json"], 1)
}

func TestRedactResultSharedBuffer(t *testing.T) {
	redact.ResetRedactionList()
	t.Cleanup(redact.ResetRedactionList)
	buf := []byte("customer account")
	const podLog = "cluster-resources/pods/logs/default/example/server.log"
	input := CollectorResult{"a.log": buf, "b.log": buf, podLog: buf}
	require.NoError(t, input.SymLinkResult("", "/example.log", podLog))
	require.NoError(t, RedactResult("", input, []*troubleshootv1beta2.Redact{
		{FileSelector: troubleshootv1beta2.FileSelector{File: "b.log"}, Removals: troubleshootv1beta2.Removals{Values: []string{"customer"}}},
		{FileSelector: troubleshootv1beta2.FileSelector{File: "example.log"}, Removals: troubleshootv1beta2.Removals{Values: []string{"account"}}},
	}))
	require.Equal(t, "customer account", string(input["a.log"]))
	require.Equal(t, "***HIDDEN*** account", string(input["b.log"]))
	require.Equal(t, "customer ***HIDDEN***", string(input[podLog]))
	require.Equal(t, string(input[podLog]), string(input["/example.log"]))
	require.Len(t, redact.GetRedactionList().ByFile["b.log"], 1)
}

func TestRedactResultArchive(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Run("disk", func(t *testing.T) { checkArchive(t, t.TempDir(), "logs.tar", "alias.log") })
	t.Run("memory", func(t *testing.T) { checkArchive(t, "", "logs.tar", "alias.log") })
	t.Run("disk archive alias", func(t *testing.T) { checkArchive(t, t.TempDir(), "data.bin", "logs.tar") })
	t.Run("memory archive alias", func(t *testing.T) { checkArchive(t, "", "data.bin", "logs.tar") })
	require.NoFileExists(t, "logs.tar")
	require.NoFileExists(t, "data.bin")
}

func checkArchive(t *testing.T, dir, file, alias string) {
	t.Helper()
	t.Cleanup(redact.ResetRedactionList)
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	const log = "password=original;"
	require.NoError(t, w.WriteHeader(&tar.Header{Name: "app.log", Size: int64(len(log)), Mode: 0600}))
	_, err := io.WriteString(w, log)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	input := NewResult()
	require.NoError(t, input.SaveResult(dir, file, &archive))
	// A second alias with a conflicting extension must not make format
	// selection depend on map iteration order.
	require.NoError(t, input.SymLinkResult(dir, "z.tgz", file))
	require.NoError(t, input.SymLinkResult(dir, alias, file))
	policy, err := redact.NewPolicy(troubleshootv1beta2.RedactorSpec{
		BuiltinRedactors: &troubleshootv1beta2.BuiltinRedactors{ExcludeFiles: []string{file, alias, "z.tgz", "app.log"}},
	})
	require.NoError(t, err)
	require.NoError(t, RedactResultWithPolicy(dir, input, policy))
	report := policy.FinishReport()
	require.Empty(t, report.SkippedBuiltinRedactors)
	require.Len(t, report.ByFile["app.log"], 1)
	if dir == "" {
		require.Equal(t, input[file], input[alias])
	} else {
		target, err := os.Readlink(filepath.Join(dir, alias))
		require.NoError(t, err)
		require.Equal(t, file, target)
	}
	f, err := input.GetReader(dir, alias)
	require.NoError(t, err)
	defer f.Close()
	r := tar.NewReader(f)
	_, err = r.Next()
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "password=***HIDDEN***;", string(got))
}
