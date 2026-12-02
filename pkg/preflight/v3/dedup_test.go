package preflight

import (
	"errors"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/loader/v3"
	"github.com/stretchr/testify/require"
)

func TestDedupChecksPreservesDistinctDefinitions(t *testing.T) {
	kinds, err := loader.LoadSpecs(`apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
spec:
  collectors:
    - postgres:
        uri: {valueFrom: {secretKeyRef: {name: db, key: first}}}
    - postgres:
        uri: {valueFrom: {secretKeyRef: {name: db, key: first}}}
    - postgres:
        uri: {valueFrom: {secretKeyRef: {name: db, key: second}}}
  analyzers:
    - textAnalyze: {checkName: smoke test, fileName: first.log}
    - textAnalyze: {checkName: smoke test, fileName: first.log}
    - textAnalyze: {checkName: smoke test, fileName: second.log}
`)
	require.NoError(t, err)
	require.Len(t, kinds.Preflights, 1)
	spec := kinds.Preflights[0].Spec
	collectors := DedupCollectors(spec.Collectors)
	require.Len(t, collectors, 2)
	require.Same(t, spec.Collectors[0], collectors[0])
	require.Same(t, spec.Collectors[2], collectors[1])

	analyzers := DedupAnalyzers(spec.Analyzers)
	require.Len(t, analyzers, 2)
	require.Same(t, spec.Analyzers[0], analyzers[0])
	require.Same(t, spec.Analyzers[2], analyzers[1])
}

type unmarshalableCheck struct{}

func (*unmarshalableCheck) MarshalJSON() ([]byte, error) {
	return nil, errors.New("invalid check")
}

func TestDedupKeepsChecksThatCannotBeMarshaled(t *testing.T) {
	first, second := &unmarshalableCheck{}, &unmarshalableCheck{}
	require.Equal(t, []*unmarshalableCheck{first, second}, dedup([]*unmarshalableCheck{first, second}))
}
