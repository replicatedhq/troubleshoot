package analyzer

import (
	"path"
	"path/filepath"
	"testing"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_namedStatusAcrossNamespaces(t *testing.T) {
	collected := map[string]string{
		"a.json": `{"items": [{"metadata": {"name": "api", "namespace": "a"}, "status": {"readyReplicas": 1}}]}`,
		"b.json": `{"items": [{"metadata": {"name": "api", "namespace": "b"}}, {"metadata": {"name": "db", "namespace": "b"}}]}`,
		"c.json": `{"items": []}`,
	}
	// like a support bundle, a pattern that matches nothing returns no files
	findFiles := func(pattern string, _ []string) (map[string][]byte, error) {
		matching := map[string][]byte{}
		for name, contents := range collected {
			if ok, _ := path.Match(filepath.Base(pattern), name); ok {
				matching[name] = []byte(contents)
			}
		}
		return matching, nil
	}
	outcomes := []*troubleshootv1beta2.Outcome{
		{Fail: &troubleshootv1beta2.SingleOutcome{When: "absent", Message: "absent"}},
		{Pass: &troubleshootv1beta2.SingleOutcome{When: "= 1", Message: "ready"}},
		{Fail: &troubleshootv1beta2.SingleOutcome{Message: "not ready"}},
	}

	for _, test := range []struct {
		name, resource, namespace string
		namespaces, want          []string
	}{
		{"only in one namespace", "db", "", nil, []string{"b/db Status: not ready"}},
		{"in several namespaces", "api", "", nil, []string{"a/api Status: ready", "b/api Status: not ready"}},
		{"absent everywhere", "nope", "", nil, []string{"nope Status: absent"}},
		{"namespaces", "api", "", []string{"c", "a"}, []string{"a/api Status: ready"}},
		{"namespace", "api", "a", nil, []string{"api Status: ready"}},
		{"namespace and namespaces", "api", "a", []string{"b"}, []string{"a/api Status: ready", "b/api Status: not ready"}},
		{"absent in namespace", "db", "a", nil, []string{"db Status: absent"}},
		{"namespace not collected", "api", "other", nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			deployments, err := analyzeDeploymentStatus(&troubleshootv1beta2.DeploymentStatus{Name: test.resource, Namespace: test.namespace, Namespaces: test.namespaces, Outcomes: outcomes}, findFiles)
			require.NoError(t, err)
			statefulsets, err := analyzeStatefulsetStatus(&troubleshootv1beta2.StatefulsetStatus{Name: test.resource, Namespace: test.namespace, Namespaces: test.namespaces, Outcomes: outcomes}, findFiles)
			require.NoError(t, err)
			for _, results := range [][]*AnalyzeResult{deployments, statefulsets} {
				var got []string
				for _, r := range results {
					got = append(got, r.Title+": "+r.Message)
				}
				assert.Equal(t, test.want, got)
			}
		})
	}

	// a missing statefulset is also reported when the spec has no outcomes
	results, err := analyzeStatefulsetStatus(&troubleshootv1beta2.StatefulsetStatus{Name: "nope", Namespace: "a"}, findFiles)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, `The statefulset "nope" was not found`, results[0].Message)
}
