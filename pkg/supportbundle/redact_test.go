package supportbundle

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	v1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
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
	upstream := testutils.ServeFromFilePath(t, bundle+"---\n"+exclusion+"---\n"+rules)
	configMap := func(value string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\ndata:\n  redactor-spec: %q\n", value)
	}
	secret := "apiVersion: v1\nkind: Secret\n"
	wrappedUpstream := testutils.ServeFromFilePath(t, bundle+"---\n"+configMap(exclusion+"---\n"+rules))
	for _, tc := range []struct {
		name      string
		upstream  string
		embedded  string
		redactors []string
		excluded  bool
		want      string
		wantErr   string
	}{
		{name: "separate URIs", redactors: []string{rules, exclusion}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "multi-document URI", redactors: []string{exclusion + "--- # custom rules\r\n" + rules}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "inline document", redactors: []string{exclusion + "--- {apiVersion: troubleshoot.sh/v1beta2, kind: Redactor, spec: {redactors: [{removals: {values: [clientID]}}]}}"}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "upstream custom rule with local exclusion", upstream: upstream, embedded: "---\n" + exclusion, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "upstream cannot exclude", upstream: upstream, want: "password=***HIDDEN***; ***HIDDEN***\n"},
		{name: "invalid upstream rule", upstream: testutils.ServeFromFilePath(t, bundle+"---\napiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec: {redactors: invalid}"), embedded: "---\n" + exclusion, wantErr: "failed to parse redactor"},
		{name: "embedded", embedded: "---\n" + exclusion + "---\n" + rules, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "ConfigMap", embedded: "---\n" + exclusion + "---\n" + configMap(rules+"---\n# end\n---\n"), excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "Secret data", redactors: []string{exclusion + "---\n" + secret + "data:\n  redactor-spec: " + base64.StdEncoding.EncodeToString([]byte(rules))}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "Secret stringData", redactors: []string{exclusion + "---\n" + secret + fmt.Sprintf("stringData:\n  redactor-spec: %q", rules)}, excluded: true, want: "password=original; ***HIDDEN***\n"},
		{name: "wrapped upstream cannot exclude", upstream: wrappedUpstream, want: "password=***HIDDEN***; ***HIDDEN***\n"},
		{name: "invalid wrapped rule", redactors: []string{exclusion + "---\n" + configMap(strings.Replace(rules, "values:", "value:", 1))}, wantErr: "failed to parse redactor"},
		{name: "duplicate field", redactors: []string{exclusion + "---\n" + rules + "  redactors: []\n"}, wantErr: "failed to parse redactor"},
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
			spec := bundle
			if tc.upstream != "" {
				spec = fmt.Sprintf("apiVersion: troubleshoot.sh/v1beta2\nkind: SupportBundle\nspec: {uri: %q}\n", tc.upstream)
			}
			resp, err := CollectSupportBundleFromURI(testutils.ServeFromFilePath(t, spec+tc.embedded), uris, opts)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NotContains(t, err.Error(), "clientID")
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

func TestUploadRedactionReportOverlappingBundles(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	dir := t.TempDir()
	collect := func(name string, upload *v1beta2.ResultRequest) error {
		path := filepath.Join(dir, name+".log")
		if err := os.WriteFile(path, []byte("clientID\n"), 0600); err != nil {
			return err
		}
		spec := &v1beta2.SupportBundleSpec{
			HostCollectors:  []*v1beta2.HostCollect{{HostCopy: &v1beta2.HostCopy{Path: path}}},
			AfterCollection: []*v1beta2.AfterCollection{{UploadResultsTo: upload}},
		}
		rules := &v1beta2.Redactor{Spec: v1beta2.RedactorSpec{
			BuiltinRedactors: &v1beta2.BuiltinRedactors{ExcludeFiles: []string{"host-collectors/copy/*.log"}},
			Redactors:        []*v1beta2.Redact{{Name: name, Removals: v1beta2.Removals{Values: []string{"clientID"}}}},
		}}
		_, err := CollectSupportBundleFromSpec(spec, rules, SupportBundleCreateOpts{
			KubernetesRestConfig: &rest.Config{}, ProgressChan: make(chan interface{}, 10),
			Redact: true, OutputPath: filepath.Join(dir, name+".tar.gz"),
		})
		return err
	}
	reports := make(chan redact.RedactionList, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/archive" {
			// Complete a second SDK call between the first archive and its report.
			if err := collect("other", nil); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		var body struct{ Redactions redact.RedactionList }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reports <- body.Redactions
	}))
	defer srv.Close()
	require.NoError(t, collect("first", &v1beta2.ResultRequest{Method: "PUT", URI: srv.URL + "/archive", RedactURI: srv.URL + "/report"}))
	require.Len(t, reports, 1)
	report := <-reports
	const file = "host-collectors/copy/first.log"
	require.Equal(t, []string{file}, report.SkippedBuiltinRedactors)
	require.Len(t, report.ByFile, 1)
	require.Len(t, report.ByFile[file], 1)
	require.Len(t, report.ByRedactor, 1)
	require.Equal(t, report.ByFile[file], report.ByRedactor["first.literal.0"])
}
