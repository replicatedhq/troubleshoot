package preflight

import (
	"encoding/json"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClusterResourceOptionalDeploymentField(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
spec:
  analyzers:
    - clusterResource:
        checkName: Explicit nonmatch
        kind: Deployment
        name: web
        strict: true
        yamlPath: spec.paused
        regex: '^true'
        outcomes:
          - fail: {when: "true", message: paused}
          - pass: {when: "false", message: running}
    - clusterResource:
        checkName: Fail only
        kind: Deployment
        name: web
        strict: true
        yamlPath: spec.paused
        regex: '^true'
        outcomes:
          - fail: {when: "true", message: paused}
    - clusterResource:
        checkName: Named capture with fallback
        kind: Deployment
        name: web
        strict: true
        yamlPath: spec.paused
        regexGroups: '(?P<state>true)'
        outcomes:
          - fail: {when: "state == true", message: paused}
          - pass: {message: running}
`
	loaded, err := loader.LoadSpecs(t.Context(), loader.LoadOptions{Strict: true, PreflightsOnly: true, RawSpec: spec})
	require.NoError(t, err)
	require.Len(t, loaded.PreflightDocuments, 1)
	for _, paused := range []bool{false, true} {
		// Kubernetes omits spec.paused when it is false.
		data, err := json.Marshal(appsv1.DeploymentList{Items: []appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "web"},
			Spec:       appsv1.DeploymentSpec{Paused: paused},
		}}})
		require.NoError(t, err)
		if !paused {
			require.NotContains(t, string(data), `"paused"`)
		}
		collected := ClusterCollectResult{
			Context:          t.Context(),
			Spec:             loaded.PreflightDocuments[0].V1Beta2,
			AllCollectedData: map[string][]byte{"cluster-resources/deployments/default.json": data},
		}
		results := collected.Analyze()
		require.Len(t, results, 3)
		for _, result := range results {
			require.True(t, result.Strict)
			require.False(t, result.IsWarn)
			require.Equal(t, paused, result.IsFail, result.Title)
			switch {
			case paused:
				require.False(t, result.IsPass)
				require.Equal(t, "paused", result.Message)
			case result.Title == "Fail only":
				require.False(t, result.IsPass)
				require.Empty(t, result.Message)
			default:
				require.True(t, result.IsPass)
				require.Equal(t, "running", result.Message)
			}
		}
		if paused {
			require.Equal(t, constants.EXIT_CODE_FAIL, checkOutcomesToExitCode(results))
		} else {
			require.Zero(t, checkOutcomesToExitCode(results))
		}
	}
}
