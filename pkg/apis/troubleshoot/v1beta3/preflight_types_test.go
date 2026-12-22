package v1beta3

import (
	"testing"

	"github.com/stretchr/testify/require"
	yamlv2 "gopkg.in/yaml.v2"
)

func TestPreflightYAMLRoundTrip(t *testing.T) {
	const input = `apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: smoke-test
  resourceVersion: "42"
spec:
  uploadResultsTo: https://example.com/preflight
  collectors:
    - postgres:
        uri: postgres://database/app
    - postgres:
        uri: {valueFrom: {secretKeyRef: {name: database, key: uri}}}
  remoteCollectors:
    - time: {}
  analyzers:
    - clusterResource: {kind: Node}
    - clusterResource: {kind: Node, clusterScoped: false}
`
	var spec Preflight
	require.NoError(t, yamlv2.Unmarshal([]byte(input), &spec))
	require.True(t, spec.Spec.Analyzers[0].ClusterResource.ClusterScoped)
	require.False(t, spec.Spec.Analyzers[1].ClusterResource.ClusterScoped)
	out, err := yamlv2.Marshal(spec)
	require.NoError(t, err)
	require.Contains(t, string(out), "apiVersion: troubleshoot.sh/v1beta3")
	require.Contains(t, string(out), "uploadResultsTo: https://example.com/preflight")
	require.Contains(t, string(out), "uri: postgres://database/app")
	require.Contains(t, string(out), "remoteCollectors:")
	require.Contains(t, string(out), "resourceVersion:")

	var decoded Preflight
	require.NoError(t, yamlv2.Unmarshal(out, &decoded))
	require.Equal(t, spec, decoded)
}

func TestPreflightListClusterResourceScope(t *testing.T) {
	var list PreflightList
	require.NoError(t, yamlv2.Unmarshal([]byte(`items:
  - spec:
      analyzers:
        - clusterResource: {kind: Node, clusterScoped: false}
  - spec:
      analyzers:
        - clusterResource: {kind: Node}
`), &list))
	require.Len(t, list.Items, 2)
	require.False(t, list.Items[0].Spec.Analyzers[0].ClusterResource.ClusterScoped)
	require.True(t, list.Items[1].Spec.Analyzers[0].ClusterResource.ClusterScoped)
}

func TestPreflightPartialYAML(t *testing.T) {
	var spec Preflight
	require.NoError(t, yamlv2.Unmarshal([]byte(`spec:
  analyzers:
    - clusterResource: {kind: Node, clusterScoped: false, name: old}
`), &spec))
	require.NoError(t, yamlv2.Unmarshal([]byte("metadata: {name: updated}"), &spec))
	require.Equal(t, "updated", spec.Name)
	require.Len(t, spec.Spec.Analyzers, 1)
	require.False(t, spec.Spec.Analyzers[0].ClusterResource.ClusterScoped)

	require.NoError(t, yamlv2.Unmarshal([]byte("spec: {analyzers: [{clusterResource: {name: new}}]}"), &spec))
	resource := spec.Spec.Analyzers[0].ClusterResource
	require.Equal(t, "new", resource.Name)
	require.Equal(t, "Node", resource.Kind)
	require.False(t, resource.ClusterScoped)
}

func TestPreflightListPartialYAML(t *testing.T) {
	var list PreflightList
	require.NoError(t, yamlv2.Unmarshal([]byte("items: [{spec: {analyzers: [{clusterVersion: {}}]}}]"), &list))
	require.NoError(t, yamlv2.Unmarshal([]byte("metadata: {resourceVersion: '42'}"), &list))
	require.Equal(t, "42", list.ResourceVersion)
	require.Len(t, list.Items, 1)
	require.Len(t, list.Items[0].Spec.Analyzers, 1)
	require.NotNil(t, list.Items[0].Spec.Analyzers[0].ClusterVersion)
}

func TestPreflightClusterResourceScopeOnReuse(t *testing.T) {
	var spec Preflight
	for _, tc := range []struct {
		fields string
		scope  bool
	}{
		{"kind: Node", true},
		{"kind: Deployment", false},
		{"kind: Deployment, clusterScoped: true", true},
		{"name: renamed", true},
		{"kind: Deployment, clusterScoped: null", false},
		{"kind: Node, clusterScoped: false", false},
		{"kind: Node", true},
	} {
		doc := "spec: {analyzers: [{clusterResource: {" + tc.fields + "}}]}"
		require.NoError(t, yamlv2.Unmarshal([]byte(doc), &spec))
		require.Len(t, spec.Spec.Analyzers, 1)
		require.Equal(t, tc.scope, spec.Spec.Analyzers[0].ClusterResource.ClusterScoped, tc.fields)
	}
}
