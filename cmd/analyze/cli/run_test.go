package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadAnalyzerSpecsClusterResource(t *testing.T) {
	const spec = `apiVersion: troubleshoot.sh/v1beta2
kind: Analyzer
spec:
  analyzers:
    - clusterResource:
        kind: Deployment
        name: demo
        yamlPath: spec.replicas
        expectedValue: 2
        outcomes:
          - pass: {when: true, message: ok}
    - clusterResource: {kind: Node}
    - clusterResource: {kind: Node, clusterScoped: false}
`
	path := filepath.Join(t.TempDir(), "analyzer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(spec), 0600))
	analyzers, err := loadAnalyzerSpecs(path)
	require.NoError(t, err)
	require.Len(t, analyzers, 3)
	require.Equal(t, "2", analyzers[0].ClusterResource.ExpectedValue)
	require.Equal(t, "true", analyzers[0].ClusterResource.Outcomes[0].Pass.When)
	require.True(t, analyzers[1].ClusterResource.ClusterScoped)
	require.False(t, analyzers[2].ClusterResource.ClusterScoped)
}
