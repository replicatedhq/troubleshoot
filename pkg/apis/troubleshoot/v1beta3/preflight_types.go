package v1beta3

import (
	"encoding/json"
	"fmt"

	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	yamlv2 "gopkg.in/yaml.v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// PreflightSpec defines the checks in a v1beta3 preflight.
type PreflightSpec struct {
	UploadResultsTo  string           `json:"uploadResultsTo,omitempty" yaml:"uploadResultsTo,omitempty"`
	Collectors       []*Collect       `json:"collectors,omitempty" yaml:"collectors,omitempty"`
	RemoteCollectors []*RemoteCollect `json:"remoteCollectors,omitempty" yaml:"remoteCollectors,omitempty"`
	Analyzers        []*Analyze       `json:"analyzers,omitempty" yaml:"analyzers,omitempty"`
	Uri              string           `json:"uri,omitempty" yaml:"uri,omitempty"`
}

// PreflightStatus is the observed state of a preflight.
type PreflightStatus struct{}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// Preflight is an application preflight spec in the troubleshoot.sh/v1beta3 API.
type Preflight struct {
	metav1.TypeMeta   `json:",inline" yaml:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Spec              PreflightSpec   `json:"spec,omitempty" yaml:"spec,omitempty"`
	Status            PreflightStatus `json:"status,omitempty" yaml:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PreflightList contains a list of preflight specs.
type PreflightList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []Preflight `json:"items" yaml:"items"`
}

func init() {
	SchemeBuilder.Register(&Preflight{}, &PreflightList{})
}

// MarshalYAML preserves Kubernetes field names and collector serialization
// when a caller uses a YAML encoder directly.
func (p Preflight) MarshalYAML() (any, error) {
	return marshalPreflightYAML(p)
}

// UnmarshalYAML accepts the same fields and collector forms as the JSON decoder.
func (p *Preflight) UnmarshalYAML(unmarshal func(any) error) error {
	return unmarshalPreflightYAML(unmarshal, p)
}

func (p PreflightList) MarshalYAML() (any, error) {
	return marshalPreflightYAML(p)
}

func (p *PreflightList) UnmarshalYAML(unmarshal func(any) error) error {
	return unmarshalPreflightYAML(unmarshal, p)
}

// Kubernetes metadata types only declare JSON field names. Use the same JSON
// representation as the Kubernetes serializer when bridging to yaml.v2.
func marshalPreflightYAML(value any) (any, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var document yamlv2.MapSlice
	if err := yamlv2.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	return document, nil
}

func unmarshalPreflightYAML(unmarshal func(any) error, value any) error {
	var document yamlv2.MapSlice
	if err := unmarshal(&document); err != nil {
		return err
	}
	data, err := yamlv2.Marshal(document)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, value); err != nil {
		return err
	}
	// The JSON bridge bypasses ClusterResource.UnmarshalYAML.
	switch p := value.(type) {
	case *Preflight:
		return v1beta2.DefaultClusterResourceScopes(data, p.Spec.Analyzers)
	case *PreflightList:
		var raw struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := yaml.Unmarshal(data, &raw); err != nil {
			return err
		}
		// A metadata-only update keeps the previously decoded items.
		if raw.Items == nil {
			return nil
		}
		if len(raw.Items) != len(p.Items) {
			return fmt.Errorf("expected %d preflights in source document, found %d", len(p.Items), len(raw.Items))
		}
		for i, item := range raw.Items {
			if err := v1beta2.DefaultClusterResourceScopes(item, p.Items[i].Spec.Analyzers); err != nil {
				return err
			}
		}
	}
	return nil
}
