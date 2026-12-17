package specs

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/google/uuid"
	"github.com/replicatedhq/troubleshoot/internal/testutils"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/replicatedhq/troubleshoot/pkg/types"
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

func TestOverlappingRedactorSources(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
---
apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  builtinRedactors: {excludeFiles: ["logs/*.log"]}
  redactors: [{name: embedded, removals: {values: [clientID]}}]
`)
	}))
	defer server.Close()
	extra := testutils.ServeFromFilePath(t, `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  redactors: [{name: extra, removals: {values: [accountID]}}]`)
	vp := viper.New()
	vp.Set("redactors", []string{server.URL, extra, extra})
	kinds, err := LoadFromCLIArgs(t.Context(), nil, []string{server.URL}, vp)
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load())
	require.Len(t, kinds.SupportBundlesV1Beta2, 1)
	rules, err := kinds.MergedRedactor()
	require.NoError(t, err)
	require.NotNil(t, rules)
	require.Len(t, rules.Spec.Redactors, 2)
	require.Equal(t, "extra", rules.Spec.Redactors[0].Name)
	require.Equal(t, "embedded", rules.Spec.Redactors[1].Name)
	require.NotNil(t, rules.Spec.BuiltinRedactors)
	require.Equal(t, []string{"logs/*.log"}, rules.Spec.BuiltinRedactors.ExcludeFiles)
}

func TestOverlappingSourceRequiresRedactor(t *testing.T) {
	bundle := testutils.ServeFromFilePath(t, "apiVersion: troubleshoot.sh/v1beta2\nkind: SupportBundle")
	empty := testutils.ServeFromFilePath(t, "")
	vp := viper.New()
	vp.Set("redactors", []string{bundle})
	_, err := LoadFromCLIArgs(t.Context(), nil, []string{bundle}, vp)
	require.ErrorIs(t, err, loader.ErrInvalidRedactor)

	vp.Set("redactors", []string{empty})
	_, err = LoadFromCLIArgs(t.Context(), nil, []string{bundle, empty}, vp)
	require.ErrorIs(t, err, loader.ErrInvalidRedactor)
}

func TestRedactorHTTPStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec: {builtinRedactors: {excludeFiles: ['**']}}")
	}))
	defer server.Close()
	source := server.URL + "/rules?token=private"
	vp := viper.New()
	vp.Set("redactors", []string{source})
	_, err := LoadFromCLIArgs(t.Context(), nil, nil, vp)
	require.ErrorContains(t, err, "503")
	require.NotContains(t, err.Error(), "private")

	// Optional URL inputs may be skipped, but their error bodies must never supply rules.
	got, err := LoadFromCLIArgs(t.Context(), nil, []string{source}, viper.New())
	require.NoError(t, err)
	require.Empty(t, got.RedactorsV1Beta2)
}

func TestRedactorDownloadError(t *testing.T) {
	const source = "https://user:password@rules.example.com/private/rules?token=secret"
	vp := viper.New()
	vp.Set("redactors", []string{source})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for _, args := range [][]string{nil, {source}} {
		_, err := LoadFromCLIArgs(ctx, nil, args, vp)
		require.ErrorIs(t, err, context.Canceled)
		var exitErr *types.ExitCodeError
		require.ErrorAs(t, err, &exitErr)
		require.Equal(t, constants.EXIT_CODE_CATCH_ALL, exitErr.ExitStatus())
		require.EqualError(t, err, "failed to download Redactor input from rules.example.com: context canceled")
	}
}

func TestRedactorDownloadCauses(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&net.DNSError{Name: "private.example.org", Err: "no such host"}, "DNS lookup failed"},
		{syscall.ECONNREFUSED, "connection refused"},
		{&tls.CertificateVerificationError{Err: fmt.Errorf("private certificate")}, "TLS certificate verification failed"},
		{fmt.Errorf("invalid Location header with private token"), "request failed"},
	} {
		cause := &url.Error{Op: "Get", URL: "https://private.example.org/?token=private", Err: tc.cause}
		err := RedactorDownloadError("rules.example.org", cause)
		require.ErrorIs(t, err, cause)
		require.EqualError(t, err, "failed to download Redactor input from rules.example.org: "+tc.want)
	}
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
	local := testutils.ServeFromFilePath(t, "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec: {redactors: [{removals: {values: [clientID]}}]}")
	specs, err := LoadFromCLIArgs(context.Background(), client, []string{local, server1.URL, server2.URL}, viper.New())

	// Restore stdout
	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)
	output := buf.String()

	require.NoError(t, err)
	require.Len(t, specs.HostCollectorsV1Beta2, 1)
	require.Len(t, specs.RedactorsV1Beta2, 1, "URL inputs must not replay earlier files")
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
			LoadAdditionalPreflightSpecFromURIs(context.Background(), kinds)
			require.NoError(t, kinds.SkippedPreflights)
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

func TestUnkeyedRedactorSources(t *testing.T) {
	const rules = `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  redactors: [{removals: {values: [clientID]}}]
`
	for _, arg := range []string{"configmap/app/rules", "secret/app/rules"} {
		t.Run(arg, func(t *testing.T) {
			meta := metav1.ObjectMeta{Name: "rules", Namespace: "app"}
			cm := &corev1.ConfigMap{ObjectMeta: meta, Data: map[string]string{"custom.yaml": rules, "template": "{{ .Release.Redactor }}"}}
			secret := &corev1.Secret{ObjectMeta: meta, Data: map[string][]byte{"custom.yaml": []byte(rules), "password": []byte("@troubleshoot.sh"), "binary": {0xff}}}
			vp := viper.New()
			vp.Set("redactors", []string{arg})
			kinds, err := LoadFromCLIArgs(context.Background(), testclient.NewSimpleClientset(cm, secret), nil, vp)
			require.NoError(t, err)
			require.Len(t, kinds.RedactorsV1Beta2, 1)

			const broken = rules + "  builtinRedactors: [clientID\n"
			cm.Data["more.yaml"] = broken
			secret.Data["more.yaml"] = []byte(broken)
			_, err = LoadFromCLIArgs(context.Background(), testclient.NewSimpleClientset(cm, secret), nil, vp)
			require.ErrorIs(t, err, loader.ErrInvalidRedactor)
			require.NotContains(t, err.Error(), "clientID")
		})
	}
}

func TestBuiltinExclusionsRequireExplicitSpec(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
spec:
  builtinRedactors:
    excludeFiles: ["logs/*.log"]
  redactors:
    - removals: {values: [clientID]}
`
	client := testclient.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "rules", Namespace: "app",
			Labels: map[string]string{"troubleshoot.sh/kind": "support-bundle"},
		},
		Data: map[string]string{"redactor-spec": spec},
	})
	vp := viper.New()
	vp.Set("namespace", "app")
	vp.Set("selector", []string{"troubleshoot.sh/kind=support-bundle"})
	vp.Set("load-cluster-specs", true)
	got, err := LoadFromCLIArgs(context.Background(), client, nil, vp)
	require.NoError(t, err)
	require.Len(t, got.RedactorsV1Beta2, 1)
	require.Nil(t, got.RedactorsV1Beta2[0].Spec.BuiltinRedactors)
	require.Len(t, got.RedactorsV1Beta2[0].Spec.Redactors, 1)

	vp.Set("load-cluster-specs", false)
	got, err = LoadFromCLIArgs(context.Background(), client, []string{"configmap/app/rules/redactor-spec"}, vp)
	require.NoError(t, err)
	require.Len(t, got.RedactorsV1Beta2, 1)
	require.NotNil(t, got.RedactorsV1Beta2[0].Spec.BuiltinRedactors)
	require.Equal(t, []string{"logs/*.log"}, got.RedactorsV1Beta2[0].Spec.BuiltinRedactors.ExcludeFiles)
}
