package v1beta2

import (
	"encoding/json"

	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
)

// Default scope while decoding so existing Go callers and explicit false values
// still use the public bool. Keep false on the wire when specs are re-encoded.
func (r *ClusterResource) UnmarshalJSON(data []byte) error {
	type plain ClusterResource
	var wire struct {
		plain
		ClusterScoped *bool `json:"clusterScoped"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = ClusterResource(wire.plain)
	if wire.ClusterScoped == nil {
		r.ClusterScoped = clusterresources.IsClusterScoped(r.Kind)
	} else {
		r.ClusterScoped = *wire.ClusterScoped
	}
	return nil
}

// UnmarshalYAML also applies the default for callers using a YAML decoder directly.
func (r *ClusterResource) UnmarshalYAML(unmarshal func(any) error) error {
	type plain ClusterResource
	var value plain
	if err := unmarshal(&value); err != nil {
		return err
	}
	*r = ClusterResource(value)
	if r.ClusterScoped || !clusterresources.IsClusterScoped(r.Kind) {
		return nil
	}
	var fields map[string]any
	if err := unmarshal(&fields); err != nil {
		return err
	}
	r.ClusterScoped = fields["clusterScoped"] == nil
	return nil
}
