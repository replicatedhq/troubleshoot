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
`
	var spec Preflight
	require.NoError(t, yamlv2.Unmarshal([]byte(input), &spec))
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
