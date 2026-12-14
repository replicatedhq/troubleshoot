package specs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/replicatedhq/troubleshoot/internal/testutils"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	testclient "k8s.io/client-go/kubernetes/fake"
)

func Test_SplitTroubleshootSecretLabelSelector(t *testing.T) {
	tests := []struct {
		name              string
		selectorString    string
		expectedSelectors []string
		expectedError     bool
	}{
		{
			name:           "Split both troubleshoot and non-troubleshoot labels",
			selectorString: "troubleshoot.io/kind=support-bundle,troubleshoot.sh/kind=support-bundle,a=b",
			expectedSelectors: []string{
				"a=b,troubleshoot.io/kind=support-bundle",
				"a=b,troubleshoot.sh/kind=support-bundle",
			},
			expectedError: false,
		},
		{
			name:              "Split only troubleshoot.io label",
			selectorString:    "troubleshoot.io/kind=support-bundle",
			expectedSelectors: []string{"troubleshoot.io/kind=support-bundle"},
			expectedError:     false,
		},
		{
			name:              "Split only troubleshoot.sh label",
			selectorString:    "troubleshoot.sh/kind=support-bundle",
			expectedSelectors: []string{"troubleshoot.sh/kind=support-bundle"},
			expectedError:     false,
		},
		{
			name:              "Split only non-troubleshoot label",
			selectorString:    "a=b",
			expectedSelectors: []string{"a=b"},
			expectedError:     false,
		},
		{
			name:              "No selector labels to split",
			selectorString:    "",
			expectedSelectors: []string{},
			expectedError:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			selector, err := labels.Parse(tt.selectorString)
			if err != nil {
				t.Errorf("Error parsing selector string: %v", err)
				return
			}

			gotSelectors, err := SplitTroubleshootSecretLabelSelector(context.TODO(), selector)
			if (err != nil) != tt.expectedError {
				t.Errorf("Expected error: %v, got: %v", tt.expectedError, err)
				return
			}

			assert.ElementsMatch(t, tt.expectedSelectors, gotSelectors)
		})
	}
}

func TestLoadFromCluster(t *testing.T) {
	theRedactor := troubleshootv1beta2.Redactor{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "troubleshoot.sh/v1beta2",
			Kind:       "Redactor",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "redact-some-content",
		},
		Spec: troubleshootv1beta2.RedactorSpec{
			Redactors: []*troubleshootv1beta2.Redact{
				{
					Name: "redact-text-1",
					Removals: troubleshootv1beta2.Removals{
						Values: []string{"TEXT"},
					},
				},
			},
		},
	}

	tests := []struct {
		name      string
		selectors []string
		namespace string
		objects   []runtime.Object
		want      *loader.TroubleshootKinds
	}{
		{
			name: "no selectors",
			want: loader.NewTroubleshootKinds(),
		},
		{
			name:      "spec in secret and default label selector",
			namespace: "bigbank",
			selectors: []string{
				"troubleshoot.sh/kind=support-bundle",
			},
			objects: []runtime.Object{
				secretObject("bigbank", map[string]string{
					"troubleshoot.io/kind": "support-bundle",
				}),
			},
			want: &loader.TroubleshootKinds{
				RedactorsV1Beta2: []troubleshootv1beta2.Redactor{theRedactor},
			},
		},
		{
			name:      "spec in secret and no selector argument passed",
			namespace: "bigbank",
			objects: []runtime.Object{
				secretObject("bigbank", map[string]string{
					"troubleshoot.io/kind": "support-bundle",
				}),
			},
			want: loader.NewTroubleshootKinds(),
		},
		{
			name:      "multiple specs default selector",
			namespace: "bigbank",
			selectors: []string{
				"troubleshoot.sh/kind=support-bundle",
			},
			objects: []runtime.Object{
				secretObject("bigbank", map[string]string{
					"troubleshoot.io/kind": "support-bundle",
				}),
				secretObject("bigbank", map[string]string{
					"troubleshoot.io/kind": "support-bundle",
				}),
			},
			want: &loader.TroubleshootKinds{
				RedactorsV1Beta2: []troubleshootv1beta2.Redactor{theRedactor, theRedactor},
			},
		},
		{
			name:      "spec in secret but different namespace",
			namespace: "bigbank",
			objects: []runtime.Object{
				secretObject("anotherbank", map[string]string{
					"troubleshoot.io/kind": "support-bundle",
				}),
			},
			want: loader.NewTroubleshootKinds(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			client := testclient.NewSimpleClientset(tt.objects...)
			got, err := LoadFromCluster(ctx, client, tt.selectors, tt.namespace)
			require.NoError(t, err)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got = %v, want %v", testutils.AsJSON(t, got), testutils.AsJSON(t, tt.want))
			}
		})
	}
}

func secretObject(ns string, selectors map[string]string) runtime.Object {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("secret-name-%s", uuid.New().String()),
			Namespace: ns,
			Labels:    selectors,
		},
		Data: map[string][]byte{
			"redactor-spec": []byte(`apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
metadata:
  name: redact-some-content
spec:
  redactors:
    - name: redact-text-1
      removals:
        values:
          - TEXT`),
		},
	}
}

func TestLoadFromURI(t *testing.T) {
	m := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`apiVersion: troubleshoot.sh/v1beta2
apiVersion: troubleshoot.sh/v1beta2
kind: HostCollector
metadata:
  name: cpu
spec:
  collectors:
    - cpu: {}
`))
	}))
	defer m.Close()

	client := testclient.NewSimpleClientset()
	specs, err := LoadFromCLIArgs(context.Background(), client, []string{m.URL}, viper.New())
	require.NoError(t, err)
	require.Len(t, specs.HostCollectorsV1Beta2, 1)
}

func TestLoadFromMultipleURIs(t *testing.T) {
	server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`apiVersion: troubleshoot.sh/v1beta2
kind: HostCollector
metadata:
  name: cpu
spec:
  collectors:
    - cpu: {}
`))
	}))
	defer server1.Close()

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}))
	// immediately close the server to force the error
	server2.Close()

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	client := testclient.NewSimpleClientset()
	specs, err := LoadFromCLIArgs(context.Background(), client, []string{server1.URL, server2.URL}, viper.New())

	// Restore stdout
	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := buf.String()

	require.NoError(t, err)
	require.Len(t, specs.HostCollectorsV1Beta2, 1)
	assert.Contains(t, output, "failed to download spec from URI")
}

func TestLoadAdditionalSpecFromURIs(t *testing.T) {
	m := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`apiVersion: troubleshoot.sh/v1beta2
apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata:
  name: preflight-2
spec:
  collectors:
    - ceph: {}
`))
	}))
	defer m.Close()
	kinds := loader.NewTroubleshootKinds()
	kinds.PreflightsV1Beta2 = []troubleshootv1beta2.Preflight{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "preflight-1",
			},
			Spec: troubleshootv1beta2.PreflightSpec{
				Uri: m.URL,
				Collectors: []*troubleshootv1beta2.Collect{
					{
						DNS: &troubleshootv1beta2.DNS{},
					},
				},
			},
		},
	}

	LoadAdditionalSpecFromURIs(context.Background(), kinds)
	require.Len(t, kinds.PreflightsV1Beta2, 1)
	require.Len(t, kinds.PreflightsV1Beta2[0].Spec.Collectors, 1)
	require.NotNil(t, kinds.PreflightsV1Beta2[0].Spec.Collectors[0].Ceph)
}

func TestEmbeddedPreflightURIReplacesStubWithFirstApplicationPreflight(t *testing.T) {
	const referenced = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: referenced-preflight
spec:
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef:
              name: database
              key: uri
`
	const legacy = `apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata:
  name: legacy-preflight
spec:
  collectors:
    - ceph: {}
`
	for _, test := range []struct {
		name          string
		body          string
		wantReference bool
	}{
		{name: "referenced first", body: referenced + "---\n" + legacy, wantReference: true},
		{name: "legacy first", body: legacy + "---\n" + referenced},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, test.body)
			}))
			t.Cleanup(server.Close)
			kinds, err := loader.LoadSpecs(context.Background(), loader.LoadOptions{
				PreflightsOnly: true,
				RawSpec: fmt.Sprintf(`apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
metadata: {name: stub}
spec:
  uri: %s
  collectors:
    - dns: {}
---
%s`, server.URL, legacy),
			})
			require.NoError(t, err)
			require.NoError(t, LoadAdditionalPreflightSpecFromURIs(context.Background(), kinds))
			require.Len(t, kinds.PreflightDocuments, 2)
			first := kinds.PreflightDocuments[0]
			if test.wantReference {
				require.Nil(t, first.V1Beta2)
				require.NotNil(t, first.V1Beta3)
				require.Equal(t, "referenced-preflight", first.V1Beta3.Name)
				require.Len(t, first.V1Beta3.Spec.Collectors, 1)
				require.NotNil(t, first.V1Beta3.Spec.Collectors[0].Postgres)
			} else {
				require.Nil(t, first.V1Beta3)
				require.NotNil(t, first.V1Beta2)
				require.Equal(t, "legacy-preflight", first.V1Beta2.Name)
				require.Len(t, first.V1Beta2.Spec.Collectors, 1)
				require.NotNil(t, first.V1Beta2.Spec.Collectors[0].Ceph)
			}
			require.Equal(t, "legacy-preflight", kinds.PreflightDocuments[1].V1Beta2.Name)

			direct, err := LoadPreflightsFromCLIArgs(context.Background(), nil, []string{server.URL}, viper.New())
			require.NoError(t, err)
			require.Len(t, direct.PreflightDocuments, 2)
			require.Equal(t, first, direct.PreflightDocuments[0])
			require.Equal(t, test.wantReference, direct.PreflightDocuments[1].V1Beta2 != nil)

			later := t.TempDir() + "/later.yaml"
			require.NoError(t, os.WriteFile(later, []byte(strings.Replace(legacy, "legacy-preflight", "later", 1)), 0600))
			combined, err := LoadPreflightsFromCLIArgs(context.Background(), nil, []string{server.URL, later}, viper.New())
			require.NoError(t, err)
			require.Len(t, combined.PreflightDocuments, 3)
			require.Equal(t, direct.PreflightDocuments, combined.PreflightDocuments[:2])
			require.Equal(t, "later", combined.PreflightDocuments[2].V1Beta2.Name)
		})
	}
}

func TestLoadPreflightsFromDiscoveredSpecsPreservesReferences(t *testing.T) {
	const preflight = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: %s
spec:
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef:
              name: database-credentials
              key: uri
`
	client := testclient.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "secret-spec", Namespace: "app", Labels: map[string]string{"app": "netbox"}},
			Data:       map[string][]byte{constants.PreflightKey: []byte(fmt.Sprintf(preflight, "secret-preflight"))},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "configmap-spec", Namespace: "app", Labels: map[string]string{"app": "netbox"}},
			Data:       map[string]string{constants.PreflightKey: fmt.Sprintf(preflight, "configmap-preflight")},
		},
	)
	t.Setenv("PREFLIGHT_LOAD_CLUSTER_SPECS", "true")
	vp := viper.New()
	vp.SetEnvPrefix("PREFLIGHT")
	vp.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	vp.AutomaticEnv()
	vp.Set("namespace", "app")
	vp.Set("selector", []string{"app=netbox"})

	kinds, err := LoadPreflightsFromCLIArgs(context.Background(), client, nil, vp)
	require.NoError(t, err)
	require.Empty(t, kinds.PreflightsV1Beta2)
	require.Len(t, kinds.PreflightDocuments, 2)
	for _, doc := range kinds.PreflightDocuments {
		require.NotNil(t, doc.V1Beta3)
		require.Equal(t, "database-credentials", doc.V1Beta3.Spec.Collectors[0].Postgres.URI.ValueFrom.SecretKeyRef.Name)
	}

	// A malformed explicit input must not prevent discovery of valid checks.
	path := t.TempDir() + "/malformed.yaml"
	malformed := strings.Replace(fmt.Sprintf(preflight, "invalid"), "key: uri", "key: [uri]", 1)
	require.NoError(t, os.WriteFile(path, []byte(malformed), 0600))
	mixed, err := LoadPreflightsFromCLIArgs(context.Background(), client, []string{path}, vp)
	require.NoError(t, err)
	require.Equal(t, kinds.PreflightDocuments, mixed.PreflightDocuments)

	for _, action := range client.Actions() {
		require.False(t, action.Matches("get", "secrets"), "references should stay unresolved during discovery")
	}
}
