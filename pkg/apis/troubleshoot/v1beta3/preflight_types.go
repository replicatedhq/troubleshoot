package v1beta3

import (
	"encoding/json"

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
	return yaml.Unmarshal(data, value)
}
