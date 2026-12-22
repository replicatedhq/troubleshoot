package analyzer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/rest/fake"
	"k8s.io/klog/v2"
)

func Test_findResource(t *testing.T) {
	tests := []struct {
		name           string
		isError        bool
		resourceExists bool
		analyzer       troubleshootv1beta2.ClusterResource
	}{
		{
			name:           "namespaced resource",
			resourceExists: true,
			analyzer: troubleshootv1beta2.ClusterResource{
				CollectorName: "Check namespaced resource",
				Kind:          "deployment",
				Namespace:     "kube-system",
				Name:          "coredns",
			},
		},
		{
			name:           "check default fallthrough with case insensitivity",
			resourceExists: true,
			analyzer: troubleshootv1beta2.ClusterResource{
				CollectorName: "Check namespaced resource",
				Kind:          "Deployment",
				Name:          "kotsadm-api",
			},
		},
		{
			name:           "cluster scoped resource",
			resourceExists: true,
			analyzer: troubleshootv1beta2.ClusterResource{
				CollectorName: "Check namespaced resource",
				Kind:          "node",
				ClusterScoped: true,
				Name:          "repldev-marc",
			},
		},
		{
			name:           "resource does not exist",
			resourceExists: false,
			analyzer: troubleshootv1beta2.ClusterResource{
				CollectorName: "Check namespaced resource",
				Kind:          "node",
				ClusterScoped: true,
				Name:          "resource-does-not-exist",
			},
		},
		{
			name:           "configmap does exist",
			resourceExists: true,
			analyzer: troubleshootv1beta2.ClusterResource{
				CollectorName: "Check namespaced resource",
				Kind:          "configmap",
				Namespace:     "kube-public",
				Name:          "kube-root-ca.crt",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {

			rootDir := filepath.Join("files", "support-bundle")
			fcp := fileContentProvider{rootDir: rootDir}

			analyzer := &test.analyzer
			item, err := FindResource(analyzer.Kind, analyzer.ClusterScoped, analyzer.Namespace, analyzer.Name, fcp.getFileContents)
			assert.Equal(t, test.resourceExists, item != nil)
			assert.Nil(t, err)
		})
	}
}

func Test_analyzeResource(t *testing.T) {
	tests := []struct {
		name         string
		isError      bool
		analyzer     troubleshootv1beta2.ClusterResource
		expectResult AnalyzeResult
	}{
		{
			name: "pass-when-pvc-exists-and-is-right-access-mode",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-rwx",
				},
				Kind:          "PersistentVolumeClaim",
				Name:          "redis-data-redis-replicas-0",
				Namespace:     "default",
				YamlPath:      "spec.accessModes.[0]",
				ExpectedValue: "ReadWriteMany",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							When:    "false",
							Message: "fail",
						},
					},
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				IsWarn:  false,
				IsFail:  false,
				Title:   "check-pvc-is-rwx",
				Message: "pass",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
			},
		},
		{
			name: "fail-when-pvc-exists-but-is-wrong-access-mode",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-rwo",
				},
				Kind:          "PersistentVolumeClaim",
				Name:          "redis-data-redis-replicas-0",
				Namespace:     "default",
				YamlPath:      "spec.accessModes.[0]",
				ExpectedValue: "ReadWriteOnce",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							When:    "false",
							Message: "fail",
						},
					},
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  false,
				IsWarn:  false,
				IsFail:  true,
				Title:   "check-pvc-is-rwo",
				Message: "fail",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
			},
		},
		{
			name: "fail-when-pvc-doesnt-exist",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-exists",
				},
				Kind:          "PersistentVolumeClaim",
				Name:          "data-postgresql-00",
				Namespace:     "default",
				YamlPath:      "metadata.name",
				ExpectedValue: "data-postgresql-00",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							When:    "false",
							Message: "fail",
						},
					},
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  false,
				IsWarn:  false,
				IsFail:  true,
				Title:   "check-pvc-exists",
				Message: "PersistentVolumeClaim data-postgresql-00 in namespace default does not exist",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			},
		},
		{
			name: "pass-when-pvc-exists-and-is-right-access-mode-regex",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-rwx",
				},
				Kind:         "PersistentVolumeClaim",
				Name:         "redis-data-redis-replicas-0",
				Namespace:    "default",
				YamlPath:     "spec.accessModes",
				RegexPattern: "ReadWriteMany",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							When:    "false",
							Message: "fail",
						},
					},
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				IsWarn:  false,
				IsFail:  false,
				Title:   "check-pvc-is-rwx",
				Message: "pass",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			},
		},
		{
			name: "pass-when-pvc-exists-and-is-at-least-8Gi-regexGroup",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-at-least-8Gi",
				},
				Kind:        "PersistentVolumeClaim",
				Name:        "data-postgresql-0",
				Namespace:   "default",
				YamlPath:    "spec.resources.requests.storage",
				RegexGroups: "(?P<PVCSize>\\d+)Gi",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "PVCSize >= 8",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "fail",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				IsWarn:  false,
				IsFail:  false,
				Title:   "check-pvc-is-at-least-8Gi",
				Message: "pass",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
			},
		},
		{
			name: "pass-when-pvc-exists-and-is-at-least-4Gi",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-at-least-4Gi",
				},
				Kind:      "PersistentVolumeClaim",
				Name:      "data-postgresql-0",
				Namespace: "default",
				YamlPath:  "spec.resources.requests.storage",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    ">= 4Gi",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "fail",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				IsWarn:  false,
				IsFail:  false,
				Title:   "check-pvc-is-at-least-4Gi",
				Message: "pass",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
			},
		},
		{
			name: "fail-when-pvc-exists-and-is-not-at-least-16Gi",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "check-pvc-is-at-least-16Gi",
				},
				Kind:      "PersistentVolumeClaim",
				Name:      "data-postgresql-0",
				Namespace: "default",
				YamlPath:  "spec.resources.requests.storage",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    ">= 16Gi",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "fail",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  false,
				IsWarn:  false,
				IsFail:  true,
				Title:   "check-pvc-is-at-least-16Gi",
				Message: "fail",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
			},
		},
		{
			name: "pass when namespace exists",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "namespace-check",
				},
				Kind:          "namespace",
				Name:          "kube-node-lease",
				ClusterScoped: true,
				YamlPath:      "status.phase",
				RegexPattern:  "Active",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "fail",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				IsWarn:  false,
				IsFail:  false,
				Title:   "namespace-check",
				Message: "pass",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			},
		},
		{
			name: "fail when the namespace does not match the regex",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "namespace-check",
				},
				Kind:          "namespace",
				Name:          "local-path-storage",
				ClusterScoped: true,
				YamlPath:      "status.phase",
				RegexPattern:  "Active",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "my custom fail message",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  false,
				IsWarn:  false,
				IsFail:  true,
				Title:   "namespace-check",
				Message: "my custom fail message",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			},
		},
		{
			name: "fail when the namespace does not exist",
			analyzer: troubleshootv1beta2.ClusterResource{
				AnalyzeMeta: troubleshootv1beta2.AnalyzeMeta{
					CheckName: "namespace-check",
				},
				Kind:          "namespace",
				Name:          "foobar",
				ClusterScoped: true,
				YamlPath:      "status.phase",
				RegexPattern:  "Active",
				Outcomes: []*troubleshootv1beta2.Outcome{
					{
						Pass: &troubleshootv1beta2.SingleOutcome{
							When:    "true",
							Message: "pass",
						},
					},
					{
						Fail: &troubleshootv1beta2.SingleOutcome{
							Message: "fail",
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  false,
				IsWarn:  false,
				IsFail:  true,
				Title:   "namespace-check",
				Message: "namespace foobar does not exist",
				IconKey: "kubernetes_text_analyze",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			},
		},
	}
	{
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				req := require.New(t)

				rootDir := filepath.Join("files", "support-bundle")
				fcp := fileContentProvider{rootDir: rootDir}

				a := AnalyzeClusterResource{
					analyzer: &test.analyzer,
				}

				actual, err := a.analyzeResource(&test.analyzer, fcp.getFileContents)
				if !test.isError {
					req.NoError(err)
					req.Equal(test.expectResult, *actual)
				} else {
					req.Error(err)
				}

			})
		}
	}
}

// Stub only the Kubernetes API. The real collector selects the resource
// versions, serializes the typed responses and chooses the bundle paths.
func collectClusterResourceFixtures(t *testing.T) collect.CollectorResult {
	t.Helper()
	var groups metav1.APIGroupList
	responses := map[string]any{
		"/api":                    metav1.APIVersions{Versions: []string{"v1"}},
		"/api/v1":                 metav1.APIResourceList{GroupVersion: "v1"},
		"/api/v1/namespaces/team": metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: "team"}},
	}
	for group, kinds := range map[string][]string{
		"apiextensions.k8s.io": {"CustomResourceDefinition"},
		"batch":                {"CronJob"},
		"networking.k8s.io":    {"Ingress", "IngressClass"},
		"policy":               {"PodDisruptionBudget"},
		"scheduling.k8s.io":    {"PriorityClass"},
		"storage.k8s.io":       {"StorageClass"},
	} {
		version := metav1.GroupVersionForDiscovery{GroupVersion: group + "/v1", Version: "v1"}
		groups.Groups = append(groups.Groups, metav1.APIGroup{
			Name: group, Versions: []metav1.GroupVersionForDiscovery{version}, PreferredVersion: version,
		})
		resources := metav1.APIResourceList{GroupVersion: version.GroupVersion}
		for _, kind := range kinds {
			resources.APIResources = append(resources.APIResources, metav1.APIResource{Kind: kind})
		}
		responses["/apis/"+version.GroupVersion] = resources
	}
	responses["/apis"] = groups
	responses["/apis/apiextensions.k8s.io/v1/customresourcedefinitions"] = json.RawMessage(`{"items":[{
		"kind":"CustomResourceDefinition","metadata":{"name":"team"},
		"spec":{"group":"example.com","names":{"plural":"widgets"},"versions":[{"name":"v1"}]}
	}]}`)
	responses["/apis/example.com/v1/widgets"] = json.RawMessage(`{"apiVersion":"example.com/v1","kind":"WidgetList","items":[]}`)
	client := fake.CreateHTTPClient(func(req *http.Request) (*http.Response, error) {
		body, ok := responses[req.URL.Path]
		if !ok {
			body = json.RawMessage(`{"items":[{"metadata":{"name":"other"}},{"metadata":{"name":"team"}}]}`)
		}
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(bytes.NewReader(data)),
		}, nil
	})
	collector := collect.CollectClusterResources{
		Collector: &troubleshootv1beta2.ClusterResources{}, Namespace: "team",
		ClientConfig: &rest.Config{Host: "https://cluster.test", Transport: client.Transport, QPS: -1},
	}
	bundle, err := collector.Collect(nil)
	require.NoError(t, err)
	return bundle
}

func TestClusterResourceKinds(t *testing.T) {
	bundle := collectClusterResourceFixtures(t)
	tested := map[string]bool{}
	for _, tc := range []struct{ kind, location string }{
		{"ConfigMap", "configmaps/team.json"},
		{"DaemonSet", "daemonsets/team.json"},
		{"Deployment", "deployments/team.json"},
		{"Ingress", "ingress/team.json"},
		{"Job", "jobs/team.json"},
		{"NetworkPolicy", "network-policy/team.json"},
		{"PersistentVolumeClaim", "pvcs/team.json"},
		{"Pod", "pods/team.json"},
		{"ReplicaSet", "replicasets/team.json"},
		{"ResourceQuota", "resource-quota/team.json"},
		{"Service", "services/team.json"},
		{"StatefulSet", "statefulsets/team.json"},
		{"CronJob", "cronjobs/team.json"},
		{"Event", "events/team.json"},
		{"LimitRange", "limitranges/team.json"},
		{"Role", "roles/team.json"},
		{"RoleBinding", "rolebindings/team.json"},
		{"ServiceAccount", "serviceaccounts/team.json"},
		{"Lease", "leases/team.json"},
		{"Endpoints", "endpoints/team.json"},
		{"EndpointSlice", "endpointslices/team.json"},
		{"PodDisruptionBudget", "pod-disruption-budgets/team.json"},
		{"ClusterRole", "clusterroles.json"},
		{"ClusterRoleBinding", "clusterrolebindings.json"},
		{"PriorityClass", "priorityclasses.json"},
		{"IngressClass", "ingress-classes.json"},
		{"VolumeAttachment", "volumeattachments.json"},
		{"CertificateSigningRequest", "certificatesigningrequests.json"},
		{"CustomResourceDefinition", "custom-resource-definitions.json"},
		{"Node", "nodes.json"},
		{"Namespace", "namespaces.json"},
		{"PersistentVolume", "pvs.json"},
		{"PV", "pvs.json"},
		{"PVC", "pvcs/team.json"},
		{"StorageClass", "storage-classes.json"},
		{"ValidatingWebhookConfiguration", "validating-webhook-configurations.json"},
		{"MutatingWebhookConfiguration", "mutating-webhook-configurations.json"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			kind := tc.kind
			switch kind {
			case "PV":
				kind = "PersistentVolume"
			case "PVC":
				kind = "PersistentVolumeClaim"
			}
			specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        kind: ` + tc.kind + `
        namespace: team
        name: team
        yamlPath: kind
        expectedValue: ` + kind + `
        outcomes:
          - pass: {message: found}
`)
			require.NoError(t, err)
			require.Len(t, specs, 1)
			results, err := Analyze(t.Context(), specs[0], func(path string) ([]byte, error) {
				require.Equal(t, "cluster-resources/"+tc.location, path)
				require.Contains(t, bundle, path)
				tested[path] = true
				return bundle[path], nil
			}, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsPass, results[0].Message)
		})
	}
	// Catch new collector lists that have no corresponding analyzer case.
	for path, data := range bundle {
		var list struct {
			Items []json.RawMessage `json:"items"`
		}
		if json.Unmarshal(data, &list) == nil && len(list.Items) > 0 {
			require.True(t, tested[path], "uncovered resource list %s", path)
		}
	}
}

func TestFindResourceNamespaceFormats(t *testing.T) {
	// The collector writes a list, an array or a single namespace depending on the collector's scope.
	for _, data := range []string{
		`{"items":[{"metadata":{"name":"team"}}]}`,
		`[{"metadata":{"name":"team"}}]`,
		`{"metadata":{"name":"team"}}`,
	} {
		get := func(string) ([]byte, error) { return []byte(data), nil }
		got, err := FindResource("Namespace", true, "", "team", get)
		require.NoError(t, err)
		require.NotNil(t, got)
		got, err = FindResource("Namespace", true, "", "other", get)
		require.NoError(t, err)
		require.Nil(t, got)
	}
}

func TestClusterResourceWarning(t *testing.T) {
	analyzer := &AnalyzeClusterResource{analyzer: &troubleshootv1beta2.ClusterResource{
		Kind: "Deployment", Name: "example", YamlPath: "spec.replicas",
		Outcomes: []*troubleshootv1beta2.Outcome{
			{Warn: &troubleshootv1beta2.SingleOutcome{When: "< 2", Message: "too few replicas"}},
		},
	}}
	results, err := analyzer.Analyze(func(string) ([]byte, error) {
		return []byte(`{"items":[{"metadata":{"name":"example"},"spec":{"replicas":1}}]}`), nil
	}, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsWarn)
	require.Equal(t, "too few replicas", results[0].Message)
}

func TestClusterResourceBlankOutcomes(t *testing.T) {
	for _, tc := range []struct{ name, field, when string }{
		{"comparison", "", "> 1"},
		{"value", "expectedValue: '2'", "true"},
		{"regex", "regex: '^2'", "true"},
		{"groups", "regexGroups: '(?P<priority>[0-9]+)'", "priority > 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        kind: PriorityClass
        name: worker
        yamlPath: value
        ` + tc.field + `
        outcomes:
          -
          - pass: {when: "` + tc.when + `", message: enough}
`)
			require.NoError(t, err)
			require.Len(t, specs, 1)
			results, err := Analyze(t.Context(), specs[0], func(path string) ([]byte, error) {
				require.Equal(t, "cluster-resources/priorityclasses.json", path)
				return []byte(`{"items":[{"metadata":{"name":"worker"},"value":2}]}`), nil
			}, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsPass)
			require.Equal(t, "enough", results[0].Message)
			require.Nil(t, specs[0].ClusterResource.Outcomes[0], "analysis must preserve the input list")
		})
	}
}

func TestClusterResourceOnlyBlankOutcomes(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.yaml"), []byte("version: v1"), 0600))
	resources := filepath.Join(dir, "cluster-resources")
	require.NoError(t, os.Mkdir(resources, 0700))
	data := []byte(`{"items":[{"metadata":{"name":"worker"},"value":1}]}`)
	require.NoError(t, os.WriteFile(filepath.Join(resources, "priorityclasses.json"), data, 0600))

	for _, outcomes := range []string{"[null]", "[null, {}, null]", "[]"} {
		t.Run(outcomes, func(t *testing.T) {
			specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        checkName: worker priority
        kind: PriorityClass
        name: worker
        yamlPath: value
        strict: true
        outcomes: ` + outcomes)
			require.NoError(t, err)
			// AnalyzeLocal skips analyzer errors, so the CLI needs a failed result.
			results, err := AnalyzeLocal(t.Context(), dir, specs, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsFail)
			require.True(t, results[0].Strict)
			require.Equal(t, "worker priority", results[0].Title)
			require.Contains(t, results[0].Message, "at least one non-empty outcome")
		})
	}
}

func TestClusterResourceLocalComparison(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.yaml"), []byte("version: v1"), 0600))
	cronjobs := filepath.Join(dir, "cluster-resources", "cronjobs")
	require.NoError(t, os.MkdirAll(cronjobs, 0700))
	data := []byte(`{"items":[
		{"metadata":{"name":"backup"},"spec":{"schedule":"@daily"}},
		{"metadata":{"name":"restore"},"spec":{"startingDeadlineSeconds":600}}
	]}`)
	require.NoError(t, os.WriteFile(filepath.Join(cronjobs, "default.json"), data, 0600))

	specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        checkName: Backup deadline
        kind: CronJob
        name: backup
        yamlPath: spec.startingDeadlineSeconds
        strict: true
        outcomes:
          - pass: {when: "<= 600", message: ok}
          - fail: {message: too late}
    - clusterResource:
        checkName: Restore deadline
        kind: CronJob
        name: restore
        yamlPath: spec.startingDeadlineSeconds
        outcomes:
          - pass: {when: "<= 600", message: ok}
          - fail: {message: too late}
`)
	require.NoError(t, err)
	results, err := AnalyzeLocal(t.Context(), dir, specs, nil)
	require.NoError(t, err)
	require.Len(t, results, 2)
	require.Equal(t, "Backup deadline", results[0].Title)
	require.True(t, results[0].Strict)
	require.True(t, results[0].IsFail)
	require.Contains(t, results[0].Message, "spec.startingDeadlineSeconds")
	require.Contains(t, results[0].Message, "missing or null")
	require.Equal(t, "Restore deadline", results[1].Title)
	require.True(t, results[1].IsPass)
	require.Equal(t, "ok", results[1].Message)
}

func TestClusterResourceLocalOutcomes(t *testing.T) {
	dir := t.TempDir()
	for file, data := range map[string]string{
		"version.yaml": "version: v1",
		"cluster-resources/cronjobs/default.json":               `{"items":[{"metadata":{"name":"backup"},"spec":{"schedule":"*/10 * * * *"}}]}`,
		"cluster-resources/pod-disruption-budgets/default.json": `{"items":[{"metadata":{"name":"gateway"},"spec":{"minAvailable":"50%"}}]}`,
		"cluster-resources/clusterroles.json":                   `{"items":[{"metadata":{"name":"writer"},"rules":[{"verbs":["*"]}]}]}`,
	} {
		path := filepath.Join(dir, file)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0600))
	}

	specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        checkName: Backup schedule
        kind: CronJob
        name: backup
        yamlPath: spec.schedule
        expectedValue: "*/5 * * * *"
        strict: true
        outcomes:
          - fail: {when: "false", message: incorrect}
          - pass: {when: "true", message: correct}
    - clusterResource:
        checkName: Gateway PDB
        kind: PodDisruptionBudget
        name: gateway
        yamlPath: spec.minAvailable
        strict: true
        outcomes:
          - pass: {when: ">= 2", message: enough}
          - fail: {message: insufficient}
    - clusterResource:
        checkName: No wildcard verbs
        kind: ClusterRole
        name: writer
        yamlPath: rules.[0].verbs
        regex: '\*'
        strict: true
        outcomes:
          - fail: {when: "true", message: wildcard forbidden, uri: "https://example.com/rbac"}
          - pass: {message: restricted access}
`)
	require.NoError(t, err)
	require.Len(t, specs, 3)
	for _, spec := range specs {
		t.Run(spec.ClusterResource.CheckName, func(t *testing.T) {
			results, err := AnalyzeLocal(t.Context(), dir, []*troubleshootv1beta2.Analyze{spec}, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			result := results[0]
			require.Equal(t, spec.ClusterResource.CheckName, result.Title)
			require.True(t, result.Strict)
			require.True(t, result.IsFail)
			require.False(t, result.IsPass)
			require.False(t, result.IsWarn)
			switch spec.ClusterResource.Kind {
			case "CronJob":
				require.Equal(t, "incorrect", result.Message)
			case "PodDisruptionBudget":
				require.Contains(t, result.Message, "spec.minAvailable")
				require.Contains(t, result.Message, "percentage")
			case "ClusterRole":
				require.Equal(t, "wildcard forbidden", result.Message)
				require.Equal(t, "https://example.com/rbac", result.URI)
				require.Empty(t, spec.ClusterResource.Outcomes[1].Pass.When)
			}
		})
	}

	// The same checks should pass for a matching schedule, a count and restricted verbs.
	specs[0].ClusterResource.ExpectedValue = "*/10 * * * *"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cluster-resources/pod-disruption-budgets/default.json"),
		[]byte(`{"items":[{"metadata":{"name":"gateway"},"spec":{"minAvailable":2}}]}`), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cluster-resources/clusterroles.json"),
		[]byte(`{"items":[{"metadata":{"name":"writer"},"rules":[{"verbs":["get"]}]}]}`), 0600))
	results, err := AnalyzeLocal(t.Context(), dir, specs, nil)
	require.NoError(t, err)
	require.Len(t, results, 3)
	for i, message := range []string{"correct", "enough", "restricted access"} {
		require.Equal(t, message, results[i].Message)
		require.True(t, results[i].IsPass)
		require.False(t, results[i].IsFail)
		require.False(t, results[i].IsWarn)
	}
}

func TestClusterResourceExpectedValueTypes(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		actual any
		match  bool
	}{
		{"@daily", "@daily", true},
		{"*", "*", true},
		{"001", "001", true},
		{"on", "on", true},
		{"*/5 * * * *", "*/10 * * * *", false},
		{`"true"`, "true", true},
		{`"true"`, `"true"`, false},
		{`'"true"'`, `"true"`, true},
		{"'001'", "001", true},
		{"'001'", "'001'", false},
		{"!!str 001", "001", true},
		{"!!str 001", "!!str 001", false},
		{"|-\n  first\n  second", "first\nsecond", true},
		{"|-\n  first\n  second", "|-\n  first\n  second", false},
		{"3", 3, true},
		{`"3"`, 3, false},
		{"true", true, true},
		{"[get, list]", []any{"get", "list"}, true},
		{"replicas: 3", map[any]any{"replicas": 3}, true},
	} {
		matched, err := resourceValueMatches(tc.raw, tc.actual)
		require.NoError(t, err, tc.raw)
		require.Equal(t, tc.match, matched, tc.raw)
	}
}

func TestClusterResourceRegexOutcomes(t *testing.T) {
	get := func(string) ([]byte, error) {
		return []byte(`{"items":[{"metadata":{"name":"writer"},"rules":[{"verbs":["get"]}]}]}`), nil
	}
	check := &troubleshootv1beta2.ClusterResource{
		Kind: "ClusterRole", ClusterScoped: true, Name: "writer", YamlPath: "rules.[0].verbs",
		RegexPattern: "get",
		Outcomes: []*troubleshootv1beta2.Outcome{
			{Warn: &troubleshootv1beta2.SingleOutcome{When: "true", Message: "first"}},
			{Fail: &troubleshootv1beta2.SingleOutcome{When: "true", Message: "second"}},
		},
	}
	a := &AnalyzeClusterResource{analyzer: check}
	results, err := a.Analyze(get, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsWarn)
	require.False(t, results[0].IsFail)
	require.False(t, results[0].IsPass)
	require.Equal(t, "first", results[0].Message)

	check.RegexPattern = ""
	check.RegexGroups = "(?P<verb>get)"
	check.Outcomes[0].Warn.When = "verb > list"
	results, err = a.Analyze(get, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsFail)
	require.NotContains(t, results[0].Message, "get", "comparison errors must not disclose captured values")
}

func TestClusterResourceRegexGroupDiagnostics(t *testing.T) {
	const capture = "private-value"
	get := func(string) ([]byte, error) {
		return []byte(`{"items":[{"metadata":{"name":"app"},"data":{"key":"` + capture + `"}}]}`), nil
	}
	for _, tc := range []struct{ name, pattern, when, message, reason string }{
		{"syntax", "(?P<value>", "", "", "missing closing )"},
		{"condition", "(?P<value>.+)", "value", "", "unable to parse regex conditional"},
		{"operator", "(?P<value>.+)", "value > other", "", `unexpected operator ">"`},
		{"numeric capture", "(?P<value>.+)", "value < 2", "", `capture "value" is not an integer`},
		{"template", "(?P<value>.+)", "", "{{ fail .value }}", "template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			t.Cleanup(klog.CaptureState().Restore)
			klog.ClearLogger()
			klog.LogToStderr(false)
			klog.SetOutput(&logs)
			a := &AnalyzeClusterResource{analyzer: &troubleshootv1beta2.ClusterResource{
				Kind: "ConfigMap", Name: "app", YamlPath: "data.key", RegexGroups: tc.pattern,
				Outcomes: []*troubleshootv1beta2.Outcome{
					{Warn: &troubleshootv1beta2.SingleOutcome{When: tc.when, Message: tc.message}},
				},
			}}
			results, err := a.Analyze(get, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsFail)
			klog.Flush()
			for _, diagnostic := range []string{logs.String(), results[0].Message} {
				require.Contains(t, diagnostic, "regexGroups")
				require.Contains(t, diagnostic, "data.key")
				require.Contains(t, diagnostic, tc.reason)
				require.NotContains(t, diagnostic, capture)
			}
		})
	}
}

func TestClusterResourceWarningOnly(t *testing.T) {
	for _, tc := range []struct{ name, field, when string }{
		{"numeric", "", "< 2"},
		{"expectedValue", "expectedValue: '0'", "true"},
		{"regex", "regex: '^0'", "true"},
		{"regexGroups", "regexGroups: '(?P<count>[0-9]+)'", "count < 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        checkName: Replica count
        kind: Deployment
        name: app
        yamlPath: spec.replicas
        strict: true
        ` + tc.field + `
        outcomes:
          - warn: {when: "` + tc.when + `", message: too few replicas}
`)
			require.NoError(t, err)
			require.Len(t, specs, 1)
			for _, replicas := range []string{"3", "0"} {
				results, err := Analyze(t.Context(), specs[0], func(string) ([]byte, error) {
					return []byte(`{"items":[{"metadata":{"name":"app"},"spec":{"replicas":` + replicas + `}}]}`), nil
				}, nil)
				require.NoError(t, err)
				require.Len(t, results, 1)
				result := results[0]
				require.True(t, result.Strict)
				require.Equal(t, "Replica count", result.Title)
				require.False(t, result.IsFail)
				require.Equal(t, replicas != "0", result.IsPass)
				require.Equal(t, replicas == "0", result.IsWarn)
				if result.IsWarn {
					require.Equal(t, "too few replicas", result.Message)
				} else {
					require.Empty(t, result.Message)
				}
			}

			// A nonmatching required pass condition must still fail.
			rule := specs[0].ClusterResource.Outcomes[0]
			rule.Pass, rule.Warn = rule.Warn, nil
			results, err := Analyze(t.Context(), specs[0], func(string) ([]byte, error) {
				return []byte(`{"items":[{"metadata":{"name":"app"},"spec":{"replicas":3}}]}`), nil
			}, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.True(t, results[0].IsFail)
		})
	}
}

func TestClusterResourceOptionalRegexWarning(t *testing.T) {
	for _, tc := range []struct {
		name, spec, pattern, groups, when string
		warn                              bool
	}{
		{"omitted", `{}`, "^true", "", "true", false},
		{"explicit false", `{"paused":false}`, "^true", "", "true", false},
		{"explicit true", `{"paused":true}`, "^true", "", "true", true},
		{"warn on nonmatch", `{}`, "^true", "", "false", true},
		{"null", `{"paused":null}`, ".*", "", "true", false},
		{"no null capture", `{}`, "", "(?P<state>.+)", "state == null", false},
		{"no empty capture", `{}`, "", "(?P<state>.*)", `state == ""`, false},
		{"group match", `{"paused":true}`, "", "(?P<state>true)", "state == true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := &troubleshootv1beta2.ClusterResource{
				Kind: "Deployment", Name: "app", YamlPath: "spec.paused",
				RegexPattern: tc.pattern, RegexGroups: tc.groups,
				Outcomes: []*troubleshootv1beta2.Outcome{
					nil,
					{Warn: &troubleshootv1beta2.SingleOutcome{When: tc.when, Message: "check rollout"}},
				},
			}
			a := &AnalyzeClusterResource{analyzer: check}
			results, err := a.Analyze(func(string) ([]byte, error) {
				return []byte(`{"items":[{"metadata":{"name":"app"},"spec":` + tc.spec + `}]}`), nil
			}, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.False(t, results[0].IsFail)
			require.Equal(t, !tc.warn, results[0].IsPass)
			require.Equal(t, tc.warn, results[0].IsWarn)
			if tc.warn {
				require.Equal(t, "check rollout", results[0].Message)
			} else {
				require.Empty(t, results[0].Message)
			}
		})
	}
}

func TestClusterResourceRegexMissingField(t *testing.T) {
	for _, tc := range []struct{ name, pattern, groups, when string }{
		{"regex", `\S+`, "", "true"},
		{"wildcard with unrelated literal", "^(nonnull|.+)$", "", "true"},
		{"wildcard including newline", "(?s)^.+$", "", "true"},
		{"character class including newline", "^[[:print:][:space:]]+$", "", "true"},
		{"capture name is not a literal", "", "(?P<null>.+)", "null == null"},
		{"regexGroups", "", `(?P<zone>\S+)`, "zone == null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := &troubleshootv1beta2.ClusterResource{
				Kind: "CronJob", Name: "backup", YamlPath: "spec.timeZone",
				RegexPattern: tc.pattern, RegexGroups: tc.groups,
				Outcomes: []*troubleshootv1beta2.Outcome{
					{Pass: &troubleshootv1beta2.SingleOutcome{When: tc.when, Message: "present"}},
				},
			}
			a := &AnalyzeClusterResource{analyzer: check}
			for _, spec := range []string{`{}`, `{"timeZone":null}`} {
				results, err := a.Analyze(func(string) ([]byte, error) {
					return []byte(`{"items":[{"metadata":{"name":"backup"},"spec":` + spec + `}]}`), nil
				}, nil)
				require.NoError(t, err)
				require.Len(t, results, 1)
				require.True(t, results[0].IsFail)
				require.False(t, results[0].IsPass)
				require.Contains(t, results[0].Message, "spec.timeZone")
				require.Contains(t, results[0].Message, "missing or null")
			}
		})
	}
}

func TestClusterResourceMissingFieldOutcomes(t *testing.T) {
	const uri = "https://example.com/rollout"
	for _, tc := range []struct{ name, pattern, groups, failWhen, passWhen string }{
		{"literal", "^null", "", "true", "false"},
		{"alternative", "^(null|false)", "", "true", "false"},
		{"anchored", "^null$", "", "true", "false"},
		{"YAML newline", `^null\n$`, "", "true", "false"},
		{"whitespace", `^null\s`, "", "true", "false"},
		{"space class", `^null[[:space:]]+$`, "", "true", "false"},
		{"capture with newline", "", `^(?P<state>null|true|false)\n$`, "state == null", ""},
		{"explicit capture", "", "^(?P<state>null|false)", "state == null", ""},
		{"negative condition", "^true", "", "false", "true"},
		{"presence fallback", `\S+`, "", "", "true"},
		{"group fallback", "", "(?P<state>true)", "", "state == true"},
		{"group presence fallback", "", `(?P<state>\S+)`, "", "state == null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := &troubleshootv1beta2.Outcome{Fail: &troubleshootv1beta2.SingleOutcome{
				When: tc.failWhen, Message: "configure the rollout", URI: uri,
			}}
			pass := &troubleshootv1beta2.Outcome{Pass: &troubleshootv1beta2.SingleOutcome{
				When: tc.passWhen, Message: "ok",
			}}
			outcomes := []*troubleshootv1beta2.Outcome{fail, pass}
			if tc.failWhen == "" {
				outcomes = []*troubleshootv1beta2.Outcome{pass, fail}
			}
			a := &AnalyzeClusterResource{analyzer: &troubleshootv1beta2.ClusterResource{
				Kind: "Deployment", Name: "app", YamlPath: "spec.paused",
				RegexPattern: tc.pattern, RegexGroups: tc.groups, Outcomes: outcomes,
			}}
			for _, spec := range []string{`{}`, `{"paused":null}`} {
				results, err := a.Analyze(func(string) ([]byte, error) {
					return []byte(`{"items":[{"metadata":{"name":"app"},"spec":` + spec + `}]}`), nil
				}, nil)
				require.NoError(t, err)
				require.Len(t, results, 1)
				require.True(t, results[0].IsFail)
				require.False(t, results[0].IsPass)
				require.Equal(t, fail.Fail.Message, results[0].Message)
				require.Equal(t, uri, results[0].URI)
			}
		})
	}
}

func TestClusterResourceNullComparison(t *testing.T) {
	get := func(string) ([]byte, error) {
		return []byte(`{"items":[{"metadata":{"name":"backup"},"spec":{"startingDeadlineSeconds":null}}]}`), nil
	}
	pass := &troubleshootv1beta2.Outcome{Pass: &troubleshootv1beta2.SingleOutcome{Message: "ok"}}
	check := &troubleshootv1beta2.ClusterResource{
		Kind: "CronJob", Name: "backup", YamlPath: "spec.startingDeadlineSeconds",
		Outcomes: []*troubleshootv1beta2.Outcome{
			{Fail: &troubleshootv1beta2.SingleOutcome{When: "> 600", Message: "too late"}},
			pass,
		},
	}
	a := &AnalyzeClusterResource{analyzer: check}
	results, err := a.Analyze(get, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsFail)
	require.Contains(t, results[0].Message, "missing or null")

	// An unconditional outcome does not need a numeric value.
	check.Outcomes = []*troubleshootv1beta2.Outcome{pass}
	results, err = a.Analyze(get, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsPass)
}

func TestClusterResourceQuantityOutcomes(t *testing.T) {
	const data = `{"items":[{"metadata":{"name":"defaults"},"spec":{"limits":[{"default":{"cpu":"100m"}}]}}]}`
	get := func(path string) ([]byte, error) {
		require.Equal(t, "cluster-resources/limitranges/default.json", path)
		return []byte(data), nil
	}
	for _, tc := range []struct {
		when       string
		fail, warn bool
	}{
		{"< 500m", true, false},
		{"<500m", false, true},
		{"<= 0.1", false, true},
		{"> 50m", true, false},
		{">=500m", false, false},
		{"== 0.1", true, false},
		{"!= 100m", false, false},
	} {
		t.Run(tc.when, func(t *testing.T) {
			condition := &troubleshootv1beta2.SingleOutcome{When: tc.when, Message: "matched"}
			outcome := &troubleshootv1beta2.Outcome{Warn: condition}
			if tc.fail {
				outcome = &troubleshootv1beta2.Outcome{Fail: condition}
			}
			a := &AnalyzeClusterResource{analyzer: &troubleshootv1beta2.ClusterResource{
				Kind: "LimitRange", Name: "defaults", YamlPath: "spec.limits.[0].default.cpu",
				Outcomes: []*troubleshootv1beta2.Outcome{
					outcome,
					{Pass: &troubleshootv1beta2.SingleOutcome{Message: "fallback"}},
				},
			}}
			results, err := a.Analyze(get, nil)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.Equal(t, tc.fail, results[0].IsFail)
			require.Equal(t, tc.warn, results[0].IsWarn)
			require.Equal(t, !tc.fail && !tc.warn, results[0].IsPass)
		})
	}
}

func TestClusterResourceInvalidComparison(t *testing.T) {
	for _, when := range []string{"<", ">=", "500m", ">< 5", "< 500m extra", "== banana"} {
		_, err := compareWhentoResource(when, "100m")
		require.Error(t, err, "when %q", when)
	}
}

func TestClusterResourceInvalidIndex(t *testing.T) {
	for _, path := range []string{"spec.versions.[1].name", "spec.versions.[-1].name", "status.conditions.[0]"} {
		a := &AnalyzeClusterResource{analyzer: &troubleshootv1beta2.ClusterResource{
			Kind: "CustomResourceDefinition", ClusterScoped: true, Name: "widgets.example.com", YamlPath: path,
		}}
		results, err := a.Analyze(func(string) ([]byte, error) {
			return []byte(`{"items":[{"metadata":{"name":"widgets.example.com"},"spec":{"versions":[{"name":"v1"}]},"status":{"conditions":[]}}]}`), nil
		}, nil)
		require.NoError(t, err)
		require.Len(t, results, 1)
		require.True(t, results[0].IsFail)
		require.Equal(t, "YAML path provided is invalid", results[0].Message)
	}
}

func TestClusterResourceMissingFromOlderBundle(t *testing.T) {
	specs, _, err := parseAnalyzers(`apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  analyzers:
    - clusterResource: {kind: ClusterRole, name: operator}
`)
	require.NoError(t, err)
	require.Len(t, specs, 1)
	results, err := Analyze(t.Context(), specs[0], func(string) ([]byte, error) {
		return nil, os.ErrNotExist
	}, nil)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].IsFail)
	require.Equal(t, "ClusterRole operator does not exist", results[0].Message)
}
