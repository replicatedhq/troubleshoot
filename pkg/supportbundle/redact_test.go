package supportbundle

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	internalspecs "github.com/replicatedhq/troubleshoot/internal/specs"
	"github.com/replicatedhq/troubleshoot/internal/testutils"
	v1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestRedactorSecret(t *testing.T) {
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n"
	const exclude = header + "  builtinRedactors: {excludeFiles: ['*.log']}"
	const mask = header + "  redactors: [{removals: {values: [clientID]}}]"
	secret := testutils.ServeFromFilePath(t, fmt.Sprintf(`apiVersion: v1
kind: Secret
data:
  support-bundle-spec: %s
stringData:
  redactor-spec: %q`, base64.StdEncoding.EncodeToString([]byte(mask)), exclude))
	rules, err := GetRedactorSpecFromURIs([]string{secret})
	require.NoError(t, err)
	require.NotNil(t, rules.BuiltinRedactors)
	require.Equal(t, []string{"*.log"}, rules.BuiltinRedactors.ExcludeFiles)
	require.Len(t, rules.Redactors, 1)
	require.Equal(t, []string{"clientID"}, rules.Redactors[0].Removals.Values)

	// The legacy API returns only custom rules, serialized as [] when empty.
	custom, err := GetRedactorsFromURIs([]string{testutils.ServeFromFilePath(t, exclude)})
	require.NoError(t, err)
	require.Equal(t, []*v1beta2.Redact{}, custom)
}

func TestRedactorErrorIdentifiesSource(t *testing.T) {
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n"
	first := testutils.ServeFromFilePath(t, header+"  builtinRedactors: {excludeFiles: ['*.log']}")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.NotFound(w, r)
		case "/unknown":
			fmt.Fprint(w, header+"  redactors: [{removals: {value: [private]}}]")
		}
	}))
	defer server.Close()
	for _, path := range []string{"/missing", "/empty", "/unknown"} {
		_, err := GetRedactorSpecFromURIs([]string{first, server.URL + path + "?token=private"})
		require.ErrorContains(t, err, "input 2")
		require.ErrorContains(t, err, server.Listener.Addr().String())
		require.NotContains(t, err.Error(), "private")
		if path == "/missing" {
			require.ErrorContains(t, err, "HTTP 404")
			require.ErrorIs(t, err, internalspecs.HTTPStatusError(http.StatusNotFound))
			var exitErr types.ExitError
			require.ErrorAs(t, err, &exitErr)
			require.Equal(t, constants.EXIT_CODE_SPEC_ISSUES, exitErr.ExitStatus())
		}
	}
}

func TestRedactionFailureStopsUpload(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upload to %s", r.URL.Path)
	}))
	defer srv.Close()
	log := testutils.ServeFromFilePath(t, "password=original")
	bundle := testutils.ServeFromFilePath(t, fmt.Sprintf(`apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
    - copy: {path: %q}
  afterCollection:
    - uploadResultsTo: {method: PUT, uri: %q}
`, log, srv.URL))
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n"
	for _, tc := range []struct{ name, rule, want string }{
		{"invalid exclusion", "  builtinRedactors: {excludeFiles: ['[']}", "builtinRedactors.excludeFiles[0]"},
		{"invalid custom rule", "  redactors: [{removals: {regex: [{redactor: '['}]}}]", "failed to redact collector results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := SupportBundleCreateOpts{KubernetesRestConfig: &rest.Config{}, ProgressChan: make(chan interface{}, 10), Redact: true, OutputPath: filepath.Join(t.TempDir(), "bundle.tar.gz")}
			_, err := CollectSupportBundleFromURI(bundle, []string{testutils.ServeFromFilePath(t, header+tc.rule)}, opts)
			require.ErrorContains(t, err, tc.want)
			require.NoFileExists(t, opts.OutputPath)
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
