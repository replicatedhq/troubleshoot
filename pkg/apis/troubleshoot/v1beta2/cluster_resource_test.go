package v1beta2

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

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
