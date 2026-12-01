package preflight

import (
	"encoding/json"

	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
)

// DedupCollectors keeps the first collector with each distinct definition.
func DedupCollectors(collectors []*v1beta3.Collect) []*v1beta3.Collect {
	return dedup(collectors)
}

// DedupAnalyzers keeps the first analyzer with each distinct definition.
func DedupAnalyzers(analyzers []*v1beta3.Analyze) []*v1beta3.Analyze {
	return dedup(analyzers)
}

func dedup[T any](checks []*T) []*T {
	seen := make(map[string]struct{}, len(checks))
	unique := make([]*T, 0, len(checks))
	for _, check := range checks {
		data, err := json.Marshal(check)
		if err != nil {
			// Keep the check, matching the fallback in the v1beta2 helpers.
			unique = append(unique, check)
			continue
		}
		key := string(data)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, check)
	}
	return unique
}
