package loader

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadSpecsAllKinds(t *testing.T) {
	var documents []string
	for _, kind := range []string{
		"Analyzer", "Collector", "HostCollector", "HostPreflight",
		"Preflight", "Redactor", "RemoteCollector", "SupportBundle",
	} {
		documents = append(documents, fmt.Sprintf("apiVersion: troubleshoot.sh/v1beta3\nkind: %s\n", kind))
	}
	kinds, err := LoadSpecs(strings.Join(documents, "---\n"))
	require.NoError(t, err)
	require.Len(t, kinds.Analyzers, 1)
	require.Len(t, kinds.Collectors, 1)
	require.Len(t, kinds.HostCollectors, 1)
	require.Len(t, kinds.HostPreflights, 1)
	require.Len(t, kinds.Preflights, 1)
	require.Len(t, kinds.Redactors, 1)
	require.Len(t, kinds.RemoteCollectors, 1)
	require.Len(t, kinds.SupportBundles, 1)
}

func TestLoadSpecsEmbedded(t *testing.T) {
	const configMap = `apiVersion: v1
kind: ConfigMap
data:
  support-bundle-spec: |
    apiVersion: troubleshoot.sh/v1beta3
    kind: SupportBundle
    metadata: {name: configured}
`
	const encoded = "apiVersion: troubleshoot.sh/v1beta3\nkind: Preflight\nmetadata: {name: encoded}\n"
	secret := fmt.Sprintf(`apiVersion: v1
kind: Secret
data:
  preflight-spec: %s
  preflight.yaml: %s
stringData:
  preflight.yaml: |
    apiVersion: troubleshoot.sh/v1beta3
    kind: Preflight
    metadata: {name: string-data}
`, base64.StdEncoding.EncodeToString([]byte(encoded)), base64.StdEncoding.EncodeToString([]byte(encoded)))

	kinds, err := LoadSpecs(configMap, secret)
	require.NoError(t, err)
	require.Len(t, kinds.SupportBundles, 1)
	require.Equal(t, "configured", kinds.SupportBundles[0].Name)
	require.Len(t, kinds.Preflights, 3)
	require.Equal(t, "encoded", kinds.Preflights[0].Name)
	require.Equal(t, "encoded", kinds.Preflights[1].Name)
	require.Equal(t, "string-data", kinds.Preflights[2].Name)
}
