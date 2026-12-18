package preflight

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClusterResourceRegexGroupConditions(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
spec:
  analyzers:
    - clusterResource:
        kind: Deployment
        name: web
        strict: true
        yamlPath: spec.replicas
        regexGroups: '%s'
        outcomes:
          - fail: {when: "%s", message: rejected}
`
	const digits = "(?P<count>[0-9]+)"
	for _, tc := range []struct {
		pattern, when, message string
		exitCode               int
	}{
		{digits, "count < 2", "rejected", constants.EXIT_CODE_FAIL},
		{digits, "count > 2", "", 0},
		{digits, "count != 2", "rejected", constants.EXIT_CODE_FAIL},
		{digits, "count != 1", "", 0},
		{digits, "count ?? 2", "unknown operator", constants.EXIT_CODE_FAIL},
		{digits, "count < 9223372036854775808", "out of range", constants.EXIT_CODE_FAIL},
		{digits, "typo < 2", "unknown capture", constants.EXIT_CODE_FAIL},
		{"(?P<count>never)", "typo < 2", "unknown capture", constants.EXIT_CODE_FAIL},
		{"(?P<count>never)", "count ?? 2", "unknown operator", constants.EXIT_CODE_FAIL},
		{"(?P<count>never)", "count < 2", "", 0},
		{"(?P<count>2)?1", "count < 2", "", 0},
	} {
		t.Run(tc.pattern+"/"+tc.when, func(t *testing.T) {
			loaded, err := loader.LoadSpecs(t.Context(), loader.LoadOptions{
				Strict: true, PreflightsOnly: true, RawSpec: fmt.Sprintf(spec, tc.pattern, tc.when),
			})
			require.NoError(t, err)
			collected := ClusterCollectResult{
				Context: t.Context(),
				Spec:    loaded.PreflightDocuments[0].V1Beta2,
				AllCollectedData: map[string][]byte{
					"cluster-resources/deployments/default.json": []byte(`{"items":[{"metadata":{"name":"web"},"spec":{"replicas":1}}]}`),
				},
			}
			results := collected.Analyze()
			require.Len(t, results, 1)
			require.True(t, results[0].Strict)
			require.Equal(t, tc.exitCode, checkOutcomesToExitCode(results))
			require.Equal(t, tc.exitCode == 0, results[0].IsPass)
			require.Equal(t, tc.exitCode == constants.EXIT_CODE_FAIL, results[0].IsFail)
			if tc.message == "" {
				require.Empty(t, results[0].Message)
			} else {
				require.Contains(t, results[0].Message, tc.message)
			}
		})
	}
}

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
    - clusterResource:
        checkName: Warn only
        kind: Deployment
        name: web
        strict: true
        yamlPath: metadata.name
        regex: '^web'
        outcomes:
          - warn: {when: "false", message: unexpected name}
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
		require.Len(t, results, 4)
		output := ShowTextResultsStructured("rollout", results)
		require.Empty(t, output.Warn)
		if paused {
			require.Len(t, output.Fail, 3)
			require.Len(t, output.Pass, 1)
			require.Equal(t, "Warn only", output.Pass[0].Title)
		} else {
			require.Empty(t, output.Fail)
			require.Len(t, output.Pass, len(results))
		}
		for _, result := range results {
			require.True(t, result.Strict)
			require.False(t, result.IsWarn)
			failed := paused && result.Title != "Warn only"
			require.Equal(t, failed, result.IsFail, result.Title)
			require.Equal(t, !failed, result.IsPass, result.Title)
			switch {
			case failed:
				require.Equal(t, "paused", result.Message)
			case result.Title == "Fail only" || result.Title == "Warn only":
				require.Empty(t, result.Message)
			default:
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

func TestClusterResourceMixedRegexOutcomes(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta2
kind: Preflight
spec:
  analyzers:
    - clusterResource:
        checkName: Deployment rollout
        kind: Deployment
        name: web
        strict: true
        yamlPath: spec.paused
        regex: '^true'
        outcomes:
          - fail: {when: "true", message: paused}
          - warn: {when: "false", message: check rollout}
`
	loaded, err := loader.LoadSpecs(t.Context(), loader.LoadOptions{Strict: true, PreflightsOnly: true, RawSpec: spec})
	require.NoError(t, err)
	for _, tc := range []struct {
		spec, message string
		exitCode      int
	}{
		{`{}`, "check rollout", constants.EXIT_CODE_WARN},
		{`{"paused":false}`, "check rollout", constants.EXIT_CODE_WARN},
		{`{"paused":true}`, "paused", constants.EXIT_CODE_FAIL},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			collected := ClusterCollectResult{
				Context: t.Context(),
				Spec:    loaded.PreflightDocuments[0].V1Beta2,
				AllCollectedData: map[string][]byte{
					"cluster-resources/deployments/default.json": []byte(`{"items":[{"metadata":{"name":"web"},"spec":` + tc.spec + `}]}`),
				},
			}
			results := collected.Analyze()
			require.Len(t, results, 1)
			require.True(t, results[0].Strict)
			require.False(t, results[0].IsPass)
			require.Equal(t, tc.exitCode == constants.EXIT_CODE_WARN, results[0].IsWarn)
			require.Equal(t, tc.exitCode == constants.EXIT_CODE_FAIL, results[0].IsFail)
			require.Equal(t, tc.message, results[0].Message)
			require.Equal(t, tc.exitCode, checkOutcomesToExitCode(results))
		})
	}
}
