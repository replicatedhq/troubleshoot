package v1beta2

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	yamlv2 "gopkg.in/yaml.v2"
	"sigs.k8s.io/yaml"
)

func TestClusterResourcePartialYAML(t *testing.T) {
	var resource ClusterResource
	require.NoError(t, yamlv2.Unmarshal([]byte("kind: Node\nclusterScoped: false\nname: old"), &resource))
	require.NoError(t, yamlv2.Unmarshal([]byte("name: new"), &resource))
	require.Equal(t, "new", resource.Name)
	require.Equal(t, "Node", resource.Kind)
	require.False(t, resource.ClusterScoped)

	require.NoError(t, yamlv2.Unmarshal([]byte("kind: ClusterRole"), &resource))
	require.True(t, resource.ClusterScoped)

	require.NoError(t, yamlv2.Unmarshal([]byte("kind: Deployment"), &resource))
	require.False(t, resource.ClusterScoped)

	require.NoError(t, yamlv2.UnmarshalStrict([]byte("kind: Deployment\nclusterScoped: true"), &resource))
	require.True(t, resource.ClusterScoped)
	require.NoError(t, yamlv2.Unmarshal([]byte("name: renamed"), &resource))
	require.True(t, resource.ClusterScoped)
}

func TestClusterResourceDecodeOptions(t *testing.T) {
	const data = `{"kind":"Deployment","namespce":"team"}`
	var resource ClusterResource
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.DisallowUnknownFields()
	require.ErrorContains(t, decoder.Decode(&resource), "namespce")
	require.ErrorContains(t, yaml.UnmarshalStrict([]byte(data), &resource), "namespce")

	// Non-strict callers can still ignore unknown fields and decode partial updates.
	require.NoError(t, json.Unmarshal([]byte(data), &resource))
	require.NoError(t, json.Unmarshal([]byte(`{"name":"demo"}`), &resource))
	require.Equal(t, "Deployment", resource.Kind)
	require.Equal(t, "demo", resource.Name)
}
