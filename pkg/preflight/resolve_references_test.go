package preflight

import (
	"context"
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

const referencePreflight = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: application
  namespace: app
spec:
  collectors:
    - postgres:
        collectorName: app-postgres
        uri:
          valueFrom:
            secretKeyRef:
              namespace: databases
              name: postgres-credentials
              key: uri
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
	require.NoError(t, os.WriteFile(path, []byte(referencePreflight), 0600))
	kinds, err := specs.LoadPreflightsFromCLIArgs(ctx, client, []string{path}, viper.New())
	require.NoError(t, err)
	require.Len(t, kinds.PreflightsV1Beta3, 1)
	require.Empty(t, kinds.PreflightsV1Beta2)
	require.Empty(t, client.Actions())

	dryRun, err := kinds.ToYaml()
	require.NoError(t, err)
	require.Contains(t, dryRun, "secretKeyRef:")
	require.NotContains(t, dryRun, "fixture-secret")

	prepared, err := resolvePreflightReferences(ctx, kinds.PreflightsV1Beta3[0], client, "current")
	require.NoError(t, err)
	resolvedSpecs, failures := applyReferenceFailures([]resolvedPreflight{prepared})
	require.Len(t, resolvedSpecs, 1)
	resolved := resolvedSpecs[0]
	require.Empty(t, failures)
	require.Len(t, resolved.Spec.Collectors, 3)
	require.Equal(t, connectionURI, resolved.Spec.Collectors[0].Postgres.URI)
	require.Equal(t, "postgres://postgres.example.invalid/app", resolved.Spec.Collectors[1].Postgres.URI)
	require.NotNil(t, resolved.Spec.Collectors[2].Data)
	require.Len(t, client.Actions(), 1)
	require.Equal(t, "databases", client.Actions()[0].GetNamespace())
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
			require.Len(t, kinds.PreflightsV1Beta3, 1)

			prepared, err := resolvePreflightReferences(ctx, kinds.PreflightsV1Beta3[0], client, "current")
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
	require.Len(t, kinds.PreflightsV1Beta3, 1)
	prepared, err := resolvePreflightReferences(ctx, kinds.PreflightsV1Beta3[0], client, "current")
	require.NoError(t, err)
	require.Empty(t, prepared.failures)
	require.Empty(t, client.Actions())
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

func TestReferencedApplicationPreflightRunsFromStdin(t *testing.T) {
	var credentialRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/databases/secrets/postgres-credentials":
			credentialRequests.Add(1)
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
	fixture := strings.Replace(referencePreflight, `    - postgres:
        collectorName: literal-postgres
        uri: postgres://postgres.example.invalid/app
`, "", 1)
	fixture = strings.Replace(fixture, "  analyzers:\n", `---
apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata:
  name: application-checks
spec:
  analyzers:
`, 1)
	path := filepath.Join(dir, "preflight.yaml")
	require.NoError(t, os.WriteFile(path, []byte(fixture), 0600))
	stdin, err := os.Open(path)
	require.NoError(t, err)
	oldStdin := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = stdin.Close()
	})

	outputPath := filepath.Join(dir, "results.json")
	err = RunPreflights(false, outputPath, "json", []string{"-"})
	var exitErr types.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, constants.EXIT_CODE_FAIL, exitErr.ExitStatus())
	require.EqualValues(t, 1, credentialRequests.Load())
	output, err := os.ReadFile(outputPath)
	require.NoError(t, err)
	require.Contains(t, string(output), `"title": "Unrelated check"`)
	require.Contains(t, string(output), `"title": "Application PostgreSQL"`)
	require.Contains(t, string(output), `"strict": true`)
}
