package v1beta2

import (
	"fmt"

	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	"sigs.k8s.io/yaml"
)

// DefaultClusterResourceScopes applies the defaults for a decoded spec before
// any analyzers are filtered or reordered. Keep the standard JSON decoder in
// charge of field validation and YAML scalar conversions. Only reread the scope
// fields when the public bool cannot distinguish an omitted value from false.
func DefaultClusterResourceScopes(doc []byte, analyzers []*Analyze) error {
	var raw struct {
		Spec struct {
			Analyzers []struct {
				ClusterResource struct {
					ClusterScoped *bool `json:"clusterScoped"`
				} `json:"clusterResource"`
			} `json:"analyzers"`
		} `json:"spec"`
	}
	for i, a := range analyzers {
		if a == nil || a.ClusterResource == nil {
			continue
		}
		r := a.ClusterResource
		if r.ClusterScoped || !clusterresources.IsClusterScoped(r.Kind) {
			continue
		}
		if raw.Spec.Analyzers == nil {
			if err := yaml.Unmarshal(doc, &raw); err != nil {
				return fmt.Errorf("read clusterResource scopes: %w", err)
			}
			if len(raw.Spec.Analyzers) != len(analyzers) {
				return fmt.Errorf("expected %d analyzers in source document, found %d", len(analyzers), len(raw.Spec.Analyzers))
			}
		}
		r.ClusterScoped = raw.Spec.Analyzers[i].ClusterResource.ClusterScoped == nil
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
	if !value.ClusterScoped && clusterresources.IsClusterScoped(value.Kind) {
		var fields map[string]any
		if err := unmarshal(&fields); err != nil {
			return err
		}
		value.ClusterScoped = fields["clusterScoped"] == nil
	}
	*r = ClusterResource(value)
	return nil
}
