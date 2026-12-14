package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/specs"
	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	v2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/multitype"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

const referenceURI = `        uri:
          valueFrom:
            secretKeyRef:
              namespace: databases
              name: postgres-credentials
              key: uri`

const referencePreflight = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: application
  namespace: app
spec:
  collectors:
    - postgres:
        collectorName: app-postgres
` + referenceURI + `
    - postgres:
        collectorName: literal-postgres
        uri: postgres://postgres.example.invalid/app
    - data:
        name: files
        collectorName: sanity.txt
        data: ready
  analyzers:
    - postgres:
        checkName: Application PostgreSQL
        collectorName: app-postgres
        strict: true
        outcomes:
          - pass:
              message: connected
    - textAnalyze:
        checkName: Unrelated check
        collectorName: files
        fileName: sanity.txt
        regex: ready
        outcomes:
          - pass:
              message: ready
`

func TestReferencedPreflightKeepsSecretUnresolvedUntilExecution(t *testing.T) {
	ctx := context.Background()
	const connectionURI = "postgres://user:fixture-secret@postgres.example.invalid/app"
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "postgres-credentials"},
		Data:       map[string][]byte{"uri": []byte(connectionURI)},
	})
	path := filepath.Join(t.TempDir(), "preflight.yaml")
	wrapped := "apiVersion: v1\nkind: Secret\nstringData:\n  preflight.yaml: |\n    " + strings.ReplaceAll(referencePreflight, "\n", "\n    ")
	require.NoError(t, os.WriteFile(path, []byte(wrapped), 0600))
	kinds, err := specs.LoadPreflightsFromCLIArgs(ctx, client, []string{path}, viper.New())
	require.NoError(t, err)
	require.Len(t, kinds.PreflightDocuments, 1)
	require.Empty(t, kinds.PreflightsV1Beta2)
	require.Empty(t, client.Actions())

	dryRun, err := kinds.ToYaml()
	require.NoError(t, err)
	require.Contains(t, dryRun, "secretKeyRef:")
	require.NotContains(t, dryRun, "fixture-secret")

	resolvedSpecs, failures, err := resolvePreflightDocuments(ctx, kinds.PreflightDocuments, client, "current")
	require.NoError(t, err)
	require.Len(t, resolvedSpecs, 1)
	resolved := resolvedSpecs[0]
	require.Empty(t, failures)
	require.Len(t, resolved.Spec.Collectors, 3)
	require.Equal(t, connectionURI, resolved.Spec.Collectors[0].Postgres.URI)
	require.Len(t, resolved.Spec.Analyzers, 2)
	require.Equal(t, resolved.Spec.Collectors[0].Postgres.CollectorName, resolved.Spec.Analyzers[0].Postgres.CollectorName)
	require.Equal(t, "postgres://postgres.example.invalid/app", resolved.Spec.Collectors[1].Postgres.URI)
	require.NotNil(t, resolved.Spec.Collectors[2].Data)
	require.Len(t, client.Actions(), 1)
	require.Equal(t, "databases", client.Actions()[0].GetNamespace())
}

func TestPreflightInputIgnoresUnrelatedSupportBundleReferences(t *testing.T) {
	const bundle = `apiVersion: troubleshoot.sh/v1beta3
kind: SupportBundle
spec:
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef:
              name: other-database
              key: uri
---
`
	path := filepath.Join(t.TempDir(), "rendered.yaml")
	require.NoError(t, os.WriteFile(path, []byte(bundle+referencePreflight), 0600))
	client := fake.NewSimpleClientset()
	kinds, err := specs.LoadPreflightsFromCLIArgs(context.Background(), client, []string{path}, viper.New())
	require.NoError(t, err)
	require.Empty(t, client.Actions())
	require.Len(t, kinds.PreflightDocuments, 1)
	require.Empty(t, kinds.SupportBundlesV1Beta2)
}

func TestMixedPreflightDocumentOrder(t *testing.T) {
	const legacy = `apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata:
  name: second
spec:
  collectors:
    - data:
        name: second.txt
        data: ready
`
	path := filepath.Join(t.TempDir(), "mixed.yaml")
	require.NoError(t, os.WriteFile(path, []byte(referencePreflight+"---\n"+legacy), 0600))
	kinds, err := readSpecs([]string{path})
	require.NoError(t, err)
	dryRun, err := kinds.ToYaml()
	require.NoError(t, err)
	require.Contains(t, dryRun, "name: application")
	require.Contains(t, dryRun, "name: second")
	require.Less(t, strings.Index(dryRun, "name: application"), strings.Index(dryRun, "name: second"))

	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "postgres-credentials"},
		Data:       map[string][]byte{"uri": []byte("postgres://user:fixture-password@postgres.example.invalid/app")},
	})
	resolved, failures, err := resolvePreflightDocuments(context.Background(), kinds.PreflightDocuments, client, "current")
	require.NoError(t, err)
	require.Empty(t, failures)
	require.Len(t, resolved, 1)
	require.Equal(t, "application", resolved[0].Name)
	require.Len(t, resolved[0].Spec.Collectors, 4)
	require.Equal(t, "app-postgres", resolved[0].Spec.Collectors[0].Postgres.CollectorName)
	require.Equal(t, "second.txt", resolved[0].Spec.Collectors[3].Data.Name)
	after, err := kinds.ToYaml()
	require.NoError(t, err)
	require.Equal(t, dryRun, after)
}

func TestReferencedPreflightFailurePreservesUnrelatedCheck(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "missing",
			err:  apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "postgres-credentials"),
			want: "Verify the referenced namespace, resource name, and key.",
		},
		{
			name: "forbidden",
			err:  apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "postgres-credentials", errors.New("fixture-sensitive-detail")),
			want: "Grant the preflight identity permission",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			client.PrependReactor("get", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, test.err
			})
			path := filepath.Join(t.TempDir(), "preflight.yaml")
			require.NoError(t, os.WriteFile(path, []byte(strings.Replace(referencePreflight, "              namespace: databases\n", "", 1)), 0600))
			kinds, err := specs.LoadPreflightsFromCLIArgs(ctx, client, []string{path}, viper.New())
			require.NoError(t, err)
			require.Len(t, kinds.PreflightDocuments, 1)

			prepared, err := resolvePreflightReferences(ctx, *kinds.PreflightDocuments[0].V1Beta3, client, "current")
			require.NoError(t, err)
			resolvedSpecs, failures := applyReferenceFailures([]resolvedPreflight{prepared})
			require.Len(t, resolvedSpecs, 1)
			resolved := resolvedSpecs[0]
			require.Len(t, failures, 1)
			require.True(t, failures[0].IsFail)
			require.True(t, failures[0].Strict)
			require.Equal(t, "Application PostgreSQL", failures[0].Title)
			require.Contains(t, failures[0].Message, test.want)
			require.NotContains(t, failures[0].Message, "fixture-sensitive-detail")
			require.Len(t, client.Actions(), 1)
			require.Equal(t, "app", client.Actions()[0].GetNamespace())

			require.Len(t, resolved.Spec.Collectors, 2)
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, constants.VERSION_FILENAME), []byte("fixture"), 0600))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "files"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "files", "sanity.txt"), []byte("ready"), 0600))
			results, err := analyzer.AnalyzeLocal(ctx, dir, resolved.Spec.Analyzers, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsPass)
			require.Equal(t, "Unrelated check", results[0].Title)
			output := ShowTextResultsStructured("application", append(results, failures...))
			require.Len(t, output.Pass, 1)
			require.Len(t, output.Fail, 1)
			require.True(t, output.Fail[0].Strict)
		})
	}
}

func TestReferencedPreflightDoesNotReadExcludedCollectorSecret(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset()
	path := filepath.Join(t.TempDir(), "preflight.yaml")
	spec := strings.Replace(referencePreflight, "collectorName: app-postgres\n", "collectorName: app-postgres\n        exclude: true\n", 1)
	require.NoError(t, os.WriteFile(path, []byte(spec), 0600))
	kinds, err := specs.LoadPreflightsFromCLIArgs(ctx, client, []string{path}, viper.New())
	require.NoError(t, err)
	require.Len(t, kinds.PreflightDocuments, 1)
	prepared, err := resolvePreflightReferences(ctx, *kinds.PreflightDocuments[0].V1Beta3, client, "current")
	require.NoError(t, err)
	require.Empty(t, prepared.failures)
	require.Empty(t, client.Actions())
}

func TestReferencedPreflightHandlesEmptyTemplateEntries(t *testing.T) {
	spec := strings.Replace(referencePreflight, "  analyzers:\n", "  analyzers:\n    - null\n", 1)
	spec = strings.Replace(spec, "  collectors:\n", "  collectors:\n    - null\n", 1)
	path := filepath.Join(t.TempDir(), "preflight.yaml")
	require.NoError(t, os.WriteFile(path, []byte(spec), 0600))
	kinds, err := readSpecs([]string{path})
	require.NoError(t, err)
	require.Nil(t, validatePreflight(kinds))
	resolved, failures, err := resolvePreflightDocuments(context.Background(), kinds.PreflightDocuments, fake.NewSimpleClientset(), "app")
	require.NoError(t, err)
	require.Len(t, failures, 1)
	require.True(t, failures[0].Strict)
	require.Len(t, resolved[0].Spec.Analyzers, 1)
	require.NotNil(t, resolved[0].Spec.Analyzers[0].TextAnalyze)
}

func TestInvalidPostgresURIFailsAffectedCheck(t *testing.T) {
	for _, test := range []struct {
		name    string
		spec    string
		lookups int
	}{
		{
			name: "missing reference source",
			spec: strings.Replace(referencePreflight, "secretKeyRef:", "unknownSource:", 1),
		},
		{
			name: "empty URI with referenced TLS credentials",
			spec: strings.Replace(referencePreflight, referenceURI, `        uri: ""
        tls:
          cacert:
            valueFrom:
              configMapKeyRef:
                name: tls
                key: ca`, 1),
			lookups: 1,
		},
		{
			name: "whitespace-only ConfigMap value",
			spec: strings.Replace(referencePreflight, referenceURI, `        uri:
          valueFrom:
            configMapKeyRef:
              name: tls
              key: blank`, 1),
			lookups: 1,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preflight.yaml")
			require.NoError(t, os.WriteFile(path, []byte(test.spec), 0600))
			kinds, err := readSpecs([]string{path})
			require.NoError(t, err)
			client := fake.NewSimpleClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "tls"},
				Data:       map[string]string{"ca": "fixture-ca", "blank": " \n"},
			})
			resolved, failures, err := resolvePreflightDocuments(context.Background(), kinds.PreflightDocuments, client, "app")
			require.NoError(t, err)
			require.Len(t, client.Actions(), test.lookups)
			require.Len(t, failures, 1)
			require.True(t, failures[0].Strict)
			require.Contains(t, failures[0].Message, "uri.valueFrom")
			require.Len(t, resolved[0].Spec.Collectors, 2)
			require.Len(t, resolved[0].Spec.Analyzers, 1)
			require.NotNil(t, resolved[0].Spec.Analyzers[0].TextAnalyze)
		})
	}
}

func TestReferenceFailuresRespectPreflightGroupingAndLocalCollectors(t *testing.T) {
	check := newDatabaseCheck("postgres", "same-name")
	makeAnalyzer := func(title string) *v2.Analyze {
		return &v2.Analyze{Postgres: &v2.DatabaseAnalyze{
			AnalyzeMeta:   v2.AnalyzeMeta{CheckName: title, Strict: &multitype.BoolOrString{Type: multitype.Bool, BoolVal: true}},
			CollectorName: check.name,
		}}
	}
	const denied = "reference denied"
	resolved, results := applyReferenceFailures([]resolvedPreflight{
		{failures: []*databaseReferenceFailure{{check: check, message: denied}}},
		{spec: v2.Preflight{Spec: v2.PreflightSpec{
			Analyzers: []*v2.Analyze{makeAnalyzer("paired across documents")},
		}}},
		{spec: v2.Preflight{Spec: v2.PreflightSpec{
			Analyzers:  []*v2.Analyze{makeAnalyzer("uses local collector")},
			Collectors: []*v2.Collect{{Postgres: &v2.Database{CollectorMeta: v2.CollectorMeta{CollectorName: check.name}}}},
		}}},
		{spec: v2.Preflight{Spec: v2.PreflightSpec{
			UploadResultsTo: "https://example.invalid/preflight",
			Analyzers:       []*v2.Analyze{makeAnalyzer("other execution group")},
		}}},
	})

	require.Len(t, results, 1)
	require.Equal(t, "paired across documents", results[0].Title)
	require.Equal(t, denied, results[0].Message)
	require.True(t, results[0].Strict)
	require.Empty(t, resolved[1].Spec.Analyzers)
	require.Len(t, resolved[2].Spec.Analyzers, 1)
	require.Len(t, resolved[3].Spec.Analyzers, 1)
}

func TestNamedDatabaseFailureDoesNotAffectDefaultPostgresAnalyzer(t *testing.T) {
	strict := &multitype.BoolOrString{Type: multitype.Bool, BoolVal: true}
	preflights, failures := applyReferenceFailures([]resolvedPreflight{{
		spec: v2.Preflight{Spec: v2.PreflightSpec{
			Collectors: []*v2.Collect{{Postgres: &v2.Database{}}},
			Analyzers: []*v2.Analyze{{Postgres: &v2.DatabaseAnalyze{
				AnalyzeMeta: v2.AnalyzeMeta{CheckName: "Default database", Strict: strict},
				Outcomes:    []*v2.Outcome{{Pass: &v2.SingleOutcome{When: "connected == true", Message: "Connected"}}},
			}}},
		}},
		failures: []*databaseReferenceFailure{{
			check:   newDatabaseCheck("postgres", "db"),
			message: "reference denied",
		}},
	}})

	require.Len(t, failures, 1)
	require.Equal(t, "db", failures[0].Title)
	require.False(t, failures[0].Strict)
	require.Len(t, preflights[0].Spec.Analyzers, 1)
	results, err := analyzer.Analyze(context.Background(), preflights[0].Spec.Analyzers[0], func(path string) ([]byte, error) {
		require.Equal(t, "postgres/postgres.json", path)
		return []byte(`{"isConnected":true}`), nil
	}, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsPass)
	require.True(t, results[0].Strict)
}

func TestExcludedLocalCollectorDoesNotMaskStrictReferenceFailure(t *testing.T) {
	enabled := &multitype.BoolOrString{Type: multitype.Bool, BoolVal: true}
	preflights, failures := applyReferenceFailures([]resolvedPreflight{
		{failures: []*databaseReferenceFailure{{
			check: newDatabaseCheck("postgres", "db"), message: "reference denied",
		}}},
		{spec: v2.Preflight{Spec: v2.PreflightSpec{
			Collectors: []*v2.Collect{{Postgres: &v2.Database{
				CollectorMeta: v2.CollectorMeta{CollectorName: "db", Exclude: enabled},
			}}},
			Analyzers: []*v2.Analyze{{Postgres: &v2.DatabaseAnalyze{
				AnalyzeMeta:   v2.AnalyzeMeta{CheckName: "Application database", Strict: enabled},
				CollectorName: "db",
			}}},
		}}},
	})
	require.Len(t, failures, 1)
	require.True(t, failures[0].Strict)
	require.Equal(t, "Application database", failures[0].Title)
	require.Empty(t, preflights[1].Spec.Analyzers)
}

func TestMalformedPostgresReferenceReturnsSpecError(t *testing.T) {
	spec, _, _ := strings.Cut(referencePreflight, "    - postgres:\n        collectorName: literal-postgres")
	spec = strings.Replace(spec, "key: uri", "key: [sensitive-fixture]", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, spec)
	}))
	t.Cleanup(server.Close)
	stub := "apiVersion: troubleshoot.sh/v1beta2\nkind: Preflight\nspec:\n  uri: " + server.URL + "\n"

	for name, input := range map[string]string{"file": spec, "embedded URI": stub, "empty sibling": spec + "---\napiVersion: troubleshoot.sh/v1beta2\nkind: Preflight\n"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preflight.yaml")
			require.NoError(t, os.WriteFile(path, []byte(input), 0600))
			err := RunPreflights(false, "", "json", []string{path})
			var exitErr types.ExitError
			require.ErrorAs(t, err, &exitErr)
			require.Equal(t, constants.EXIT_CODE_SPEC_ISSUES, exitErr.ExitStatus())
			require.ErrorContains(t, err, "secretKeyRef.key")
			require.NotContains(t, err.Error(), "sensitive-fixture")
		})
	}

	t.Run("embedded URI with local fallback checks", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "preflight.yaml")
		fallback := strings.Replace(referencePreflight, "spec:\n", "spec:\n  uri: "+server.URL+"\n", 1)
		require.NoError(t, os.WriteFile(path, []byte(fallback), 0600))
		kinds, err := readSpecs([]string{path})
		require.NoError(t, err)
		require.Nil(t, validatePreflight(kinds))
		require.ErrorContains(t, kinds.SkippedPreflights, "secretKeyRef.key")
		require.Equal(t, "application", kinds.PreflightDocuments[0].V1Beta3.Name)
	})
}

func TestReferencedApplicationPreflightRunsFromStdin(t *testing.T) {
	var credentialRequests atomic.Int32
	var returnSecret atomic.Bool
	fixture := strings.Replace(referencePreflight, `    - postgres:
        collectorName: literal-postgres
        uri: postgres://postgres.example.invalid/app
`, "", 1)
	malformed := strings.Replace(fixture, "key: uri", "key: [fixture-sensitive-password]", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/preflight.yaml":
			_, _ = fmt.Fprint(w, malformed)
		case "/api/v1/namespaces/databases/secrets/postgres-credentials":
			credentialRequests.Add(1)
			if returnSecret.Load() {
				_ = json.NewEncoder(w).Encode(corev1.Secret{Data: map[string][]byte{"uri": []byte("postgres://fixture-sensitive-password@localhost:bad-port/app")}})
				return
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
		case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			_, _ = fmt.Fprint(w, `{"kind":"SelfSubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	t.Chdir(dir)
	kubeconfig := filepath.Join(dir, "kubeconfig")
	require.NoError(t, os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
current-context: test
contexts:
  - name: test
    context:
      cluster: test
      user: test
clusters:
  - name: test
    cluster:
      server: `+server.URL+`
users:
  - name: test
    user: {}
`), 0600))
	t.Setenv("KUBECONFIG", kubeconfig)
	split := strings.Replace(fixture, "  analyzers:\n", `---
apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata:
  name: application-checks
spec:
  analyzers:
`, 1)
	versionOnly := strings.Replace(fixture, "          - pass:", `          - fail:
              when: version < 14.x
              message: too old
          - pass:`, 1)
	explicit := strings.Replace(versionOnly, "          - pass:", `          - fail:
              when: connected == false
              message: connection failed
          - pass:`, 1)
	skipped := `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
spec:
  collectors: [fixture-sensitive-password]
---
apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
spec:
  collectors:
    - data: {name: files, collectorName: sanity.txt, data: ready}
  analyzers:
` + fixture[strings.Index(fixture, "    - textAnalyze:"):]
	stub := "apiVersion: troubleshoot.sh/v1beta2\nkind: Preflight\nspec:\n  uri: " + server.URL + "/preflight.yaml\n"
	for _, tc := range []struct {
		name, spec, want string
		lookups          int32
	}{
		{"forbidden across documents", split, "permission", 1},
		{"malformed URI from secret", versionOnly, "PostgreSQL version", 1},
		{"explicit connection outcome", explicit, "connection failed", 1},
		{"skipped document", skipped, "document 1", 0},
		{"malformed reference", malformed, "uri.valueFrom", 0},
		{"malformed remote reference without local checks", stub, "uri.valueFrom", 0},
		{"malformed split reference", strings.Replace(split, "key: uri", "key: [fixture-sensitive-password]", 1), "uri.valueFrom", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			returnSecret.Store(tc.spec == versionOnly || tc.spec == explicit)
			credentialRequests.Store(0)
			path := filepath.Join(t.TempDir(), "preflight.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.spec), 0600))
			stdin, err := os.Open(path)
			require.NoError(t, err)
			oldStdin := os.Stdin
			os.Stdin = stdin
			t.Cleanup(func() {
				os.Stdin = oldStdin
				_ = stdin.Close()
			})

			outputPath := filepath.Join(t.TempDir(), "results.json")
			err = RunPreflights(false, outputPath, "json", []string{"-"})
			var exitErr types.ExitError
			require.ErrorAs(t, err, &exitErr)
			require.Equal(t, constants.EXIT_CODE_FAIL, exitErr.ExitStatus())
			require.Equal(t, tc.lookups, credentialRequests.Load())
			output, err := os.ReadFile(outputPath)
			require.NoError(t, err)
			require.NotContains(t, string(output), "fixture-sensitive-password")
			var results TextOutput
			require.NoError(t, json.Unmarshal(output, &results))
			require.Len(t, results.Pass, 1)
			require.Equal(t, "Unrelated check", results.Pass[0].Title)
			require.Len(t, results.Fail, 1)
			if tc.spec == skipped {
				require.Equal(t, "Skipped preflight", results.Fail[0].Title)
			} else {
				require.Equal(t, "Application PostgreSQL", results.Fail[0].Title)
				require.True(t, results.Fail[0].Strict)
			}
			require.Contains(t, results.Fail[0].Message, tc.want)
		})
	}
}
