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
	// Changing a selector on a.log must not prevent b.log from masking its value.
	for _, exclusions := range [][]string{nil, {"unrelated.csv"}} {
		data := []byte("customer_id=abc123")
		input := CollectorResult{"a.log": data, "b.log": data}
		policy, err := redact.NewPolicy(troubleshootv1beta2.RedactorSpec{
			BuiltinRedactors: &troubleshootv1beta2.BuiltinRedactors{ExcludeFiles: exclusions},
			Redactors: []*troubleshootv1beta2.Redact{
				{FileSelector: troubleshootv1beta2.FileSelector{File: "a.log"}, Removals: troubleshootv1beta2.Removals{Values: []string{"customer_id"}}},
				{FileSelector: troubleshootv1beta2.FileSelector{File: "b.log"}, Removals: troubleshootv1beta2.Removals{Regex: []troubleshootv1beta2.Regex{{Redactor: "(customer_id=)(?P<mask>[a-z0-9]+)"}}}},
			},
		})
		require.NoError(t, err)
		require.NoError(t, RedactResultWithPolicy("", input, policy))
		require.Equal(t, "***HIDDEN***=abc123", string(input["a.log"]))
		require.Equal(t, "customer_id=***HIDDEN***", string(input["b.log"]))
	}
}

func TestRedactResultArchive(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Run("legacy", func(t *testing.T) { checkArchive(t, t.TempDir(), "logs.tar", false) })
	t.Run("memory", func(t *testing.T) { checkArchive(t, "", "logs.tar", true) })
	t.Run("archive alias", func(t *testing.T) { checkArchive(t, t.TempDir(), "data.bin", true) })
	require.NoFileExists(t, "logs.tar")
	require.NoFileExists(t, "data.bin")
}

func TestRedactResultKOTSArchive(t *testing.T) {
	t.Setenv("GODEBUG", "tarinsecurepath=0")
	const name = "manifests/app.yaml"
	for storage, dir := range map[string]string{"disk": t.TempDir(), "memory": ""} {
		t.Run(storage, func(t *testing.T) {
			t.Cleanup(redact.ResetRedactionList)
			archive := buildTar(t, []tarEntry{
				{name: "/manifests/", mode: 0755},
				{name: "/" + name, mode: 0644, content: "password=original; legacy current"},
			})
			input := NewResult()
			require.NoError(t, input.SaveResult(dir, "app.tar", bytes.NewReader(archive)))
			require.NoError(t, RedactResult(dir, input, []*troubleshootv1beta2.Redact{
				{FileSelector: troubleshootv1beta2.FileSelector{File: "/" + name}, Removals: troubleshootv1beta2.Removals{Values: []string{"legacy"}}},
				{FileSelector: troubleshootv1beta2.FileSelector{File: name}, Removals: troubleshootv1beta2.Removals{Values: []string{"current"}}},
			}))

			f, err := input.GetReader(dir, "app.tar")
			require.NoError(t, err)
			defer f.Close()
			r := tar.NewReader(f)
			header, err := r.Next()
			require.NoError(t, err)
			require.Equal(t, name, header.Name)
			got, err := io.ReadAll(r)
			require.NoError(t, err)
			require.Equal(t, "password=***HIDDEN***; ***HIDDEN*** ***HIDDEN***", string(got))
			_, err = r.Next()
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func TestDecompressFileRejectsNonLocalPaths(t *testing.T) {
	for _, name := range []string{"../outside", "/../outside", "/dir/../../outside", "//server/file"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dst := filepath.Join(parent, "bundle")
			archive := buildTar(t, []tarEntry{{name: name, content: "data"}})
			_, _, err := decompressFile(dst, bytes.NewReader(archive), "app.tar")
			require.ErrorContains(t, err, "archive member path is outside the bundle")
			require.NoFileExists(t, filepath.Join(parent, "outside"))
		})
	}
}

func TestDecompressFileRejectsConflictingPaths(t *testing.T) {
	for _, name := range []string{"app.yaml", "./app.yaml", "dir/../app.yaml"} {
		t.Run(name, func(t *testing.T) {
			archive := buildTar(t, []tarEntry{
				{name: "/app.yaml", content: "first"},
				{name: name, content: "second"},
			})
			dir := t.TempDir()
			_, _, err := decompressFile(dir, bytes.NewReader(archive), "app.tar")
			require.ErrorContains(t, err, "conflicting archive member paths")
			got, err := os.ReadFile(filepath.Join(dir, "app.yaml"))
			require.NoError(t, err)
			require.Equal(t, "first", string(got))
		})
	}
}

func TestDecompressFileCaseSensitivity(t *testing.T) {
	dir := t.TempDir()
	archive := buildTar(t, []tarEntry{
		{name: "/App.yaml", content: "first"},
		{name: "app.yaml", content: "second"},
	})
	_, _, extractErr := decompressFile(dir, bytes.NewReader(archive), "app.tar")
	first, err := os.Stat(filepath.Join(dir, "App.yaml"))
	require.NoError(t, err)
	second, err := os.Stat(filepath.Join(dir, "app.yaml"))
	require.NoError(t, err)
	if os.SameFile(first, second) {
		require.ErrorContains(t, extractErr, "conflicting archive member paths")
	} else {
		require.NoError(t, extractErr)
	}
	got, err := os.ReadFile(filepath.Join(dir, "App.yaml"))
	require.NoError(t, err)
	require.Equal(t, "first", string(got))
}

func checkArchive(t *testing.T, dir, file string, exclude bool) {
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
	if exclude {
		if dir != "" {
			// Only aliases identify the archive. Map order must not choose its format.
			require.NoError(t, input.SymLinkResult(dir, "z.tgz", file))
			require.NoError(t, input.SymLinkResult(dir, "logs.tar", file))
		}
		policy, err := redact.NewPolicy(troubleshootv1beta2.RedactorSpec{
			BuiltinRedactors: &troubleshootv1beta2.BuiltinRedactors{ExcludeFiles: []string{"**"}},
		})
		require.NoError(t, err)
		require.NoError(t, RedactResultWithPolicy(dir, input, policy))
		report := policy.FinishReport()
		require.Empty(t, report.SkippedBuiltinRedactors)
		require.Len(t, report.ByFile["app.log"], 1)
	} else {
		require.NoError(t, RedactResult(dir, input, nil))
	}
	f, err := input.GetReader(dir, "logs.tar")
	require.NoError(t, err)
	defer f.Close()
	r := tar.NewReader(f)
	_, err = r.Next()
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "password=***HIDDEN***;", string(got))
}
