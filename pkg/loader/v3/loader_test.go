package loader

import (
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/types"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

func TestLoadSpecs(t *testing.T) {
	const first = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: first
spec:
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef:
              name: database
              key: url
`
	const second = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: second
spec:
  collectors:
    - postgres:
        uri: postgres://database/app
`
	kinds, err := LoadSpecs("apiVersion: v1\nkind: ConfigMap\n--- # separator\n"+first, second)
	require.NoError(t, err)
	require.Len(t, kinds.Preflights, 2)
	require.Equal(t, "first", kinds.Preflights[0].Name)
	reference := kinds.Preflights[0].Spec.Collectors[0].Postgres.URI.ValueFrom.SecretKeyRef
	require.Equal(t, "database", reference.Name)
	require.Equal(t, "url", reference.Key)
	require.Equal(t, "second", kinds.Preflights[1].Name)
	out, err := yaml.Marshal(kinds.Preflights[1])
	require.NoError(t, err)
	require.Contains(t, string(out), "uri: postgres://database/app")
}

func TestLoadSpecsReportsInvalidPreflight(t *testing.T) {
	_, err := LoadSpecsWithOptions(LoadOptions{Strict: true}, "apiVersion: troubleshoot.sh/v1beta3\nkind: Preflight\nspec: false\n")
	require.ErrorContains(t, err, "input 1: decode document 1")
	var exitErr types.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, constants.EXIT_CODE_SPEC_ISSUES, exitErr.ExitStatus())
}

func TestClusterResourceScope(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
spec:
  analyzers:
    - clusterVersion: {}
    - clusterResource: {kind: Node, clusterScoped: false}
    - clusterResource: {kind: ClusterRole}
`
	kinds, err := LoadSpecsWithOptions(LoadOptions{Strict: true}, spec)
	require.NoError(t, err)
	require.Len(t, kinds.Preflights, 1)
	analyzers := kinds.Preflights[0].Spec.Analyzers
	require.Len(t, analyzers, 3)
	require.False(t, analyzers[1].ClusterResource.ClusterScoped)
	require.True(t, analyzers[2].ClusterResource.ClusterScoped)
}

func TestClusterResourceJSONEscapes(t *testing.T) {
	const spec = `{"apiVersion":"troubleshoot.sh/v1beta3","kind":"Preflight","spec":{"analyzers":[
		{"clusterResource":{"kind":"Node","clusterScoped":false,"outcomes":[{"pass":{"message":"\ud83d\udc4d"}}]}},
		{"clusterResource":{"kind":"ClusterRole"}}
	]}}`
	for _, strict := range []bool{false, true} {
		kinds, err := LoadSpecsWithOptions(LoadOptions{Strict: strict}, spec)
		require.NoError(t, err)
		require.Len(t, kinds.Preflights, 1)
		analyzers := kinds.Preflights[0].Spec.Analyzers
		require.Len(t, analyzers, 2)
		require.False(t, analyzers[0].ClusterResource.ClusterScoped)
		require.Equal(t, "👍", analyzers[0].ClusterResource.Outcomes[0].Pass.Message)
		require.True(t, analyzers[1].ClusterResource.ClusterScoped)
	}
}

func TestLoadSpecsContinuesAfterDocumentErrors(t *testing.T) {
	const input = `apiVersion: v1
kind: Service
spec:
  ports:
    - port: "80"
---
apiVersion: v1
kind: ConfigMap
data:
  unrelated: 80
---
apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: example
spec: {}
`
	kinds, err := LoadSpecs(input)
	require.NoError(t, err)
	require.Len(t, kinds.Preflights, 1)
	require.Equal(t, "example", kinds.Preflights[0].Name)

	kinds, err = LoadSpecsWithOptions(LoadOptions{Strict: true}, input)
	require.ErrorContains(t, err, "input 1: decode document 1")
	require.Nil(t, kinds)
}
