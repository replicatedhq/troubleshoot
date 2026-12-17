package collect

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/stretchr/testify/require"
)

func requireResultContents(t *testing.T, input CollectorResult, dir, name, want string) {
	t.Helper()
	r, err := input.GetReader(dir, filepath.FromSlash(name))
	require.NoError(t, err)
	defer r.Close()
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, want, string(got), name)
}

func TestBuiltinExclusions(t *testing.T) {
	for storage, dir := range map[string]string{"disk": t.TempDir(), "memory": ""} {
		t.Run(storage, func(t *testing.T) {
			t.Cleanup(redact.ResetRedactionList)
			input := NewResult()
			const original = "password=original; clientID\n"
			files := map[string]string{
				"logs/a.log":     original,
				"logs/z.log":     "password=original; ***HIDDEN***\n",
				"logs/sub/a.log": "password=***HIDDEN***; clientID\n",
				"other/a.log":    "password=***HIDDEN***; ***HIDDEN***\n",
			}
			for path := range files {
				require.NoError(t, input.SaveResult(dir, filepath.FromSlash(path), strings.NewReader(original)))
			}
			policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
				BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: []string{"logs/*.log", "logs/a.log"}},
				Redactors: []*v1beta2.Redact{{
					FileSelector: v1beta2.FileSelector{Files: []string{"logs/z.log", "other/*.log"}},
					Removals:     v1beta2.Removals{Values: []string{"clientID"}},
				}},
			})
			require.NoError(t, err)
			var before os.FileInfo
			if dir != "" {
				before, err = os.Stat(filepath.Join(dir, "logs/a.log"))
				require.NoError(t, err)
			}
			require.NoError(t, RedactResultWithPolicy(dir, input, policy))
			for path, want := range files {
				requireResultContents(t, input, dir, path, want)
			}
			if dir != "" {
				after, err := os.Stat(filepath.Join(dir, "logs/a.log"))
				require.NoError(t, err)
				require.True(t, os.SameFile(before, after), "no matching rules should leave the file in place")
			}
			report := policy.FinishReport()
			require.Equal(t, []string{"logs/a.log", "logs/z.log"}, report.SkippedBuiltinRedactors)
			require.Equal(t, report.SkippedBuiltinRedactors, redact.GetRedactionList().SkippedBuiltinRedactors)
			require.NotContains(t, report.ByFile, filepath.FromSlash("logs/a.log"))
			require.Len(t, report.ByFile[filepath.FromSlash("logs/z.log")], 1)
		})
	}
}

func TestBuiltinExclusionsRequireAllAliases(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	const file = "cluster-resources/pods/logs/default/example/server.log"
	const alias = "example/server.log"
	for _, tc := range []struct {
		name    string
		exclude []string
		want    string
	}{
		{"defaults", nil, "password=***HIDDEN***; ***HIDDEN***; ***HIDDEN***"},
		{"target only", []string{file}, "password=***HIDDEN***; ***HIDDEN***; ***HIDDEN***"},
		{"alias only", []string{alias}, "password=***HIDDEN***; ***HIDDEN***; ***HIDDEN***"},
		{"both", []string{file, alias}, "password=original; ***HIDDEN***; ***HIDDEN***"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			input := NewResult()
			// Unnamed pod collectors use a leading slash in the legacy analyzer key.
			require.NoError(t, input.SaveResult(dir, file, strings.NewReader("password=original; clientID; legacy")))
			require.NoError(t, input.SymLinkResult(dir, "/"+alias, file))
			policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
				BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: tc.exclude},
				Redactors: []*v1beta2.Redact{
					{FileSelector: v1beta2.FileSelector{File: alias}, Removals: v1beta2.Removals{Values: []string{"clientID"}}},
					{FileSelector: v1beta2.FileSelector{File: "/" + alias}, Removals: v1beta2.Removals{Values: []string{"legacy"}}},
				},
			})
			require.NoError(t, err)
			require.NoError(t, RedactResultWithPolicy(dir, input, policy))
			requireResultContents(t, input, dir, file, tc.want)
			requireResultContents(t, input, dir, alias, tc.want)
			report := policy.FinishReport()
			if len(tc.exclude) == 2 {
				require.Equal(t, tc.exclude, report.SkippedBuiltinRedactors)
			} else {
				raw, err := json.Marshal(report)
				require.NoError(t, err)
				require.NotContains(t, string(raw), "skippedBuiltinRedactors")
			}
		})
	}
}

func TestBuiltinExclusionsKeepYAMLRulesOnLiteralPaths(t *testing.T) {
	const file = "exports/db[1].yaml"
	input := CollectorResult{file: []byte("dsn: postgres://user:pass@host/db\n")}
	policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
		BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: []string{"exports/*.yaml"}},
		Redactors: []*v1beta2.Redact{{
			FileSelector: v1beta2.FileSelector{File: "exports/*.yaml"},
			Removals:     v1beta2.Removals{YamlPath: []string{"dsn"}},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, RedactResultWithPolicy("", input, policy))
	require.Equal(t, "dsn: '***HIDDEN***'\n", string(input[file]))
}

func TestBuiltinExclusionsWithDirectorySymlink(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	dir := t.TempDir()
	input := NewResult()
	for _, name := range []string{"logs/nested/app.log", "export.log", "other.log"} {
		require.NoError(t, input.SaveResult(dir, name, strings.NewReader("password=original; clientID")))
	}
	require.NoError(t, os.Symlink("logs", filepath.Join(dir, "linked")))
	require.NoError(t, os.Symlink("../other.log", filepath.Join(dir, "logs", "other.log")))
	input, err := CollectorResultFromBundle(dir)
	require.NoError(t, err)
	policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
		BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: []string{"logs/**", "*.log"}},
		Redactors:        []*v1beta2.Redact{{Removals: v1beta2.Removals{Values: []string{"clientID"}}}},
	})
	require.NoError(t, err)
	require.NoError(t, RedactResultWithPolicy(dir, input, policy))
	for name, want := range map[string]string{
		"linked/nested/app.log": "password=***HIDDEN***; ***HIDDEN***",
		"linked/other.log":      "password=***HIDDEN***; ***HIDDEN***",
		"export.log":            "password=original; ***HIDDEN***",
	} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, want, string(got), name)
	}
	require.Equal(t, []string{"export.log"}, policy.FinishReport().SkippedBuiltinRedactors)
}
