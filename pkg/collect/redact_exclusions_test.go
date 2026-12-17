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

func TestBuiltinExclusions(t *testing.T) {
	for _, storage := range []string{"disk", "memory"} {
		t.Run(storage, func(t *testing.T) {
			redact.ResetRedactionList()
			t.Cleanup(redact.ResetRedactionList)
			dir := ""
			if storage == "disk" {
				dir = t.TempDir()
			}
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
				r, err := input.GetReader(dir, filepath.FromSlash(path))
				require.NoError(t, err)
				got, err := io.ReadAll(r)
				require.NoError(t, err)
				require.NoError(t, r.Close())
				require.Equal(t, want, string(got), path)
			}
			if dir != "" {
				after, err := os.Stat(filepath.Join(dir, "logs/a.log"))
				require.NoError(t, err)
				require.True(t, os.SameFile(before, after), "no matching rules should leave the file in place")
			}
			report := redact.GetRedactionList()
			require.Equal(t, []string{"logs/a.log", "logs/z.log"}, report.SkippedBuiltinRedactors)
			require.NotContains(t, report.ByFile, filepath.FromSlash("logs/a.log"))
			require.Len(t, report.ByFile[filepath.FromSlash("logs/z.log")], 1)
			redact.ResetRedactionList()
			raw, err := json.Marshal(redact.GetRedactionList())
			require.NoError(t, err)
			require.JSONEq(t, `{"byFile":{},"byRedactor":{}}`, string(raw))
		})
	}
}

func TestBuiltinExclusionsRequireAllAliases(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dir     string
		exclude []string
		want    string
	}{
		{"target only", t.TempDir(), []string{"app.json"}, "password=***HIDDEN***; ***HIDDEN***"},
		{"alias only", t.TempDir(), []string{"app.yaml"}, "password=***HIDDEN***; ***HIDDEN***"},
		{"both", t.TempDir(), []string{"app.json", "app.yaml"}, "password=original; ***HIDDEN***"},
		{"memory target only", "", []string{"app.json"}, "password=***HIDDEN***; ***HIDDEN***"},
		{"memory both", "", []string{"app.json", "app.yaml"}, "password=original; ***HIDDEN***"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ResetRedactionList()
			t.Cleanup(redact.ResetRedactionList)
			dir := tc.dir
			input := NewResult()
			require.NoError(t, input.SaveResult(dir, "app.json", strings.NewReader("password=original; clientID")))
			require.NoError(t, input.SymLinkResult(dir, "app.yaml", "app.json"))
			policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
				BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: tc.exclude},
				Redactors: []*v1beta2.Redact{{
					FileSelector: v1beta2.FileSelector{File: "app.yaml"},
					Removals:     v1beta2.Removals{Values: []string{"clientID"}},
				}},
			})
			require.NoError(t, err)
			require.NoError(t, RedactResultWithPolicy(dir, input, policy))
			for _, file := range []string{"app.json", "app.yaml"} {
				r, err := input.GetReader(dir, file)
				require.NoError(t, err)
				got, err := io.ReadAll(r)
				require.NoError(t, err)
				require.NoError(t, r.Close())
				require.Equal(t, tc.want, string(got))
			}
			if dir == "" {
				require.Same(t, &input["app.json"][0], &input["app.yaml"][0])
			}
			if len(tc.exclude) == 2 {
				require.Equal(t, tc.exclude, redact.GetRedactionList().SkippedBuiltinRedactors)
			} else {
				require.Empty(t, redact.GetRedactionList().SkippedBuiltinRedactors)
			}
		})
	}
}

func TestBuiltinExclusionsUnnamedLogs(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	const file = "cluster-resources/pods/logs/default/example/server.log"
	const alias = "example/server.log"
	for _, dir := range []string{"", t.TempDir()} {
		input := NewResult()
		require.NoError(t, input.SaveResult(dir, file, strings.NewReader("password=original; clientID; legacy")))
		require.NoError(t, input.SymLinkResult(dir, "/"+alias, file))
		require.NoError(t, input.SymLinkResult(dir, "app/"+alias, file))
		policy, err := redact.NewPolicy(v1beta2.RedactorSpec{
			BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: []string{"cluster-resources/**", alias, "app/**"}},
			Redactors: []*v1beta2.Redact{
				{FileSelector: v1beta2.FileSelector{File: alias}, Removals: v1beta2.Removals{Values: []string{"clientID"}}},
				{FileSelector: v1beta2.FileSelector{File: "/" + alias}, Removals: v1beta2.Removals{Values: []string{"legacy"}}},
			},
		})
		require.NoError(t, err)
		policy.StartReport()
		require.NoError(t, RedactResultWithPolicy(dir, input, policy))
		r, err := input.GetReader(dir, "/"+alias)
		require.NoError(t, err)
		got, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		require.Equal(t, "password=original; ***HIDDEN***; ***HIDDEN***", string(got))
		require.Equal(t, []string{"app/" + alias, file, alias}, policy.FinishReport().SkippedBuiltinRedactors)
	}
}

func TestBuiltinExclusionsKeepYAMLRulesOnLiteralPaths(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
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
	redact.ResetRedactionList()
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
	require.Equal(t, []string{"export.log"}, redact.GetRedactionList().SkippedBuiltinRedactors)
}
