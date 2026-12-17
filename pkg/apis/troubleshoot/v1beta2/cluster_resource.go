package v1beta2

import (
	"encoding/json"
	"fmt"

	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	"sigs.k8s.io/yaml"
)

// DefaultClusterResourceScopes applies the defaults for a decoded spec before
// any analyzers are filtered or reordered. Keep the standard JSON decoder in
// charge of field validation and YAML scalar conversions. When the decoded bool
// differs from the kind's default, it can be an explicit override or a value
// retained from a previous decode into the same object.
func DefaultClusterResourceScopes(doc []byte, analyzers []*Analyze) error {
	var raw struct {
		Spec struct {
			Analyzers []struct {
				ClusterResource struct {
					Kind          string `json:"kind"`
					ClusterScoped *bool  `json:"clusterScoped"`
				} `json:"clusterResource"`
			} `json:"analyzers"`
		} `json:"spec"`
	}
	for i, a := range analyzers {
		if a == nil || a.ClusterResource == nil {
			continue
		}
		r := a.ClusterResource
		inferred := clusterresources.IsClusterScoped(r.Kind)
		if r.ClusterScoped == inferred {
			continue
		}
		if raw.Spec.Analyzers == nil {
			// JSON can contain escaped surrogate pairs that YAML rejects.
			var err error
			if json.Valid(doc) {
				err = json.Unmarshal(doc, &raw)
			} else {
				err = yaml.Unmarshal(doc, &raw)
			}
			if err != nil {
				return fmt.Errorf("read clusterResource scopes: %w", err)
			}
			// A partial update can leave existing analyzers in the destination.
			if raw.Spec.Analyzers == nil {
				return nil
			}
			if len(raw.Spec.Analyzers) != len(analyzers) {
				return fmt.Errorf("expected %d analyzers in source document, found %d", len(analyzers), len(raw.Spec.Analyzers))
			}
		}
		fields := raw.Spec.Analyzers[i].ClusterResource
		if fields.Kind != "" && fields.ClusterScoped == nil {
			r.ClusterScoped = inferred
		}
	}
	return nil
}

// UnmarshalYAML also applies the default for callers using a YAML decoder directly.
func (r *ClusterResource) UnmarshalYAML(unmarshal func(any) error) error {
	type plain ClusterResource
	value := plain(*r)
	if err := unmarshal(&value); err != nil {
		return err
	}
	inferred := clusterresources.IsClusterScoped(value.Kind)
	if value.ClusterScoped != inferred {
		var fields map[string]any
		if err := unmarshal(&fields); err != nil {
			return err
		}
		// A name-only update must not infer scope from a previously decoded kind.
		if fields["kind"] != nil && fields["clusterScoped"] == nil {
			value.ClusterScoped = inferred
		}
	}
	*r = ClusterResource(value)
	return nil
}
