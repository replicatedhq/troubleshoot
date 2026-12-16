package supportbundle

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestCollectSupportBundleFromURIBuiltinExclusions(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	require.NoError(t, os.WriteFile(log, []byte("password=original; clientID\n"), 0600))
	bundle := fmt.Sprintf(`
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
    - copy:
        path: %q
`, log)
	rules := `
apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  redactors:
    - removals: {values: [clientID]}
`
	const exclusion = `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  builtinRedactors: {excludeFiles: ["host-collectors/copy/*.log"]}
`
	t.Cleanup(redact.ResetRedactionList)
	for _, tc := range []struct {
		name      string
		embedded  string
		redactors []string
		excluded  bool
		want      string
		wantErr   string
	}{
		{name: "separate URIs", redactors: []string{rules, exclusion}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "multi-document URI", redactors: []string{exclusion + "--- # custom rules\r\n" + rules}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "embedded", embedded: "---\n" + exclusion + "---\n" + rules, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "unrelated document", embedded: "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: other}\n---\n" + rules, want: "password=***HIDDEN***; ***HIDDEN***\n"},
		{name: "default", redactors: []string{rules}, want: "password=***HIDDEN***; ***HIDDEN***\n"},
		{name: "unknown kind after exclusion", redactors: []string{exclusion + "---\napiVersion: troubleshoot.sh/v1beta2\nkind: Redactorr\n"}, wantErr: "failed to parse redactor from doc 2"},
		{name: "invalid glob", redactors: []string{"apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n  builtinRedactors: {excludeFiles: ['[']}"}, wantErr: "builtinRedactors.excludeFiles[0]"},
		{name: "invalid custom rule", redactors: []string{exclusion + "---\napiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n  redactors: [{removals: {regex: [{redactor: '['}]}}]"}, wantErr: "failed to redact collector results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uris []string
			for _, spec := range tc.redactors {
				uris = append(uris, testutils.ServeFromFilePath(t, spec))
			}
			opts := SupportBundleCreateOpts{
				KubernetesRestConfig: &rest.Config{},
				ProgressChan:         make(chan interface{}, 10),
				Redact:               true,
				OutputPath:           filepath.Join(t.TempDir(), "bundle.tar.gz"),
			}
			resp, err := CollectSupportBundleFromURI(testutils.ServeFromFilePath(t, bundle+tc.embedded), uris, opts)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NoFileExists(t, opts.OutputPath)
				return
			}
			require.NoError(t, err)
			tmp, root, err := analyzer.DownloadAndExtractSupportBundle(resp.ArchivePath)
			require.NoError(t, err)
			defer os.RemoveAll(tmp)
			const file = "host-collectors/copy/app.log"
			got, err := os.ReadFile(filepath.Join(root, file))
			require.NoError(t, err)
			require.Equal(t, tc.want, string(got))
			if tc.excluded {
				require.Equal(t, []string{file}, redact.GetRedactionList().SkippedBuiltinRedactors)
			} else {
				require.Empty(t, redact.GetRedactionList().SkippedBuiltinRedactors)
			}
		})
	}
}
