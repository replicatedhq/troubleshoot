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
	bundle := testutils.ServeFromFilePath(t, fmt.Sprintf(`
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
    - copy:
        path: %q
`, log))
	rules := testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  redactors:
    - removals: {values: [clientID]}
`)
	for _, tc := range []struct {
		name    string
		extra   string
		want    string
		wantErr string
	}{
		{"default", "", "password=***HIDDEN***; ***HIDDEN***\n", ""},
		{"excluded", `builtinRedactors: {excludeFiles: ["host-collectors/copy/*.log"]}`, "password=original; ***HIDDEN***\n", ""},
		{"invalid glob", `builtinRedactors: {excludeFiles: ["["]}`, "", "builtinRedactors.excludeFiles[0]"},
		{"invalid custom rule", `redactors: [{removals: {regex: [{redactor: "["}]}}]`, "", "failed to redact collector results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ResetRedactionList()
			t.Cleanup(redact.ResetRedactionList)
			uris := []string{rules}
			if tc.extra != "" {
				uris = append(uris, testutils.ServeFromFilePath(t, "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n  "+tc.extra+"\n"))
			}
			opts := SupportBundleCreateOpts{
				KubernetesRestConfig: &rest.Config{},
				ProgressChan:         make(chan interface{}, 10),
				Redact:               true,
				OutputPath:           filepath.Join(t.TempDir(), "bundle.tar.gz"),
			}
			resp, err := CollectSupportBundleFromURI(bundle, uris, opts)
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
			if tc.extra != "" {
				require.Equal(t, []string{file}, redact.GetRedactionList().SkippedBuiltinRedactors)
			} else {
				require.Empty(t, redact.GetRedactionList().SkippedBuiltinRedactors)
			}
		})
	}
}
