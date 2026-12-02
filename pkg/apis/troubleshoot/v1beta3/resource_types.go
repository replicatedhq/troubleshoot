package v1beta3

import (
	v1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Analyzer defines cluster or host analyzers.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type Analyzer v1beta2.Analyzer

// CollectorSpec defines cluster and host data collection.
type CollectorSpec struct {
	Collectors      []*Collect         `json:"collectors,omitempty" yaml:"collectors,omitempty"`
	HostCollectors  []*HostCollect     `json:"hostCollectors,omitempty" yaml:"hostCollectors,omitempty"`
	AfterCollection []*AfterCollection `json:"afterCollection,omitempty" yaml:"afterCollection,omitempty"`
	Uri             string             `json:"uri,omitempty" yaml:"uri,omitempty"`
}

// Collector defines collectors, including database collectors with valueFrom support.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type Collector struct {
	metav1.TypeMeta   `json:",inline" yaml:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Spec              CollectorSpec   `json:"spec,omitempty" yaml:"spec,omitempty"`
	Status            CollectorStatus `json:"status,omitempty" yaml:"status,omitempty"`
}

// HostCollector defines data collection on a host.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type HostCollector v1beta2.HostCollector

// HostPreflight defines preflight checks that run on a host.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type HostPreflight v1beta2.HostPreflight

// Redactor defines patterns to redact from collected data.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type Redactor v1beta2.Redactor

// RemoteCollector defines collection on Kubernetes nodes.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RemoteCollector v1beta2.RemoteCollector

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// AnalyzerList contains a list of Analyzer resources.
type AnalyzerList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []Analyzer `json:"items" yaml:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// CollectorList contains a list of Collector resources.
type CollectorList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []Collector `json:"items" yaml:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// HostCollectorList contains a list of HostCollector resources.
type HostCollectorList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []HostCollector `json:"items" yaml:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// HostPreflightList contains a list of HostPreflight resources.
type HostPreflightList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []HostPreflight `json:"items" yaml:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RedactorList contains a list of Redactor resources.
type RedactorList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []Redactor `json:"items" yaml:"items"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// RemoteCollectorList contains a list of RemoteCollector resources.
type RemoteCollectorList struct {
	metav1.TypeMeta `json:",inline" yaml:",inline"`
	metav1.ListMeta `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Items           []RemoteCollector `json:"items" yaml:"items"`
}

func init() {
	SchemeBuilder.Register(
		&Analyzer{}, &AnalyzerList{},
		&Collector{}, &CollectorList{},
		&HostCollector{}, &HostCollectorList{},
		&HostPreflight{}, &HostPreflightList{},
		&Redactor{}, &RedactorList{},
		&RemoteCollector{}, &RemoteCollectorList{},
	)
}
