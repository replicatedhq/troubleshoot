package preflight

import (
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/loader/v3"
	"github.com/stretchr/testify/require"
)

func TestConcatPreflightSpec(t *testing.T) {
	kinds, err := loader.LoadSpecs(`apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: first
spec:
  uploadResultsTo: https://example.com/first
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef:
              name: database
              key: url
---
apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
metadata:
  name: second
spec:
  uploadResultsTo: https://example.com/second
  collectors:
    - runPod:
        name: smoke-test
  remoteCollectors:
    - time: {}
  analyzers:
    - textAnalyze:
        checkName: smoke test
`)
	require.NoError(t, err)
	first, second := &kinds.Preflights[0], &kinds.Preflights[1]
	combined := ConcatPreflightSpec(first, second)
	require.Equal(t, "troubleshoot.sh/v1beta3", combined.APIVersion)
	require.Equal(t, "first", combined.Name)
	require.Equal(t, "https://example.com/first", combined.Spec.UploadResultsTo)
	require.Len(t, combined.Spec.Collectors, 2)
	require.Len(t, combined.Spec.RemoteCollectors, 1)
	require.Len(t, combined.Spec.Analyzers, 1)

	combined.Spec.Collectors[0].Postgres.URI.ValueFrom.SecretKeyRef.Name = "different"
	combined.Spec.Collectors[1].RunPod.Name = "different"
	require.Equal(t, "database", first.Spec.Collectors[0].Postgres.URI.ValueFrom.SecretKeyRef.Name)
	require.Equal(t, "smoke-test", second.Spec.Collectors[0].RunPod.Name)
	require.Nil(t, ConcatPreflightSpec(nil, nil))
}
