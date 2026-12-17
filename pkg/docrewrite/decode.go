package docrewrite

import (
	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Decode applies spec defaults that depend on whether fields were present in
// the source document. Do this before any version conversion or filtering.
func Decode(decoder runtime.Decoder, doc []byte) (runtime.Object, *schema.GroupVersionKind, error) {
	obj, gvk, err := decoder.Decode(doc, nil, nil)
	if err != nil {
		return nil, gvk, err
	}
	var analyzers []*v1beta2.Analyze
	switch spec := obj.(type) {
	case *v1beta2.Analyzer:
		analyzers = spec.Spec.Analyzers
	case *v1beta2.Preflight:
		analyzers = spec.Spec.Analyzers
	case *v1beta2.SupportBundle:
		analyzers = spec.Spec.Analyzers
	case *v1beta3.Analyzer:
		analyzers = spec.Spec.Analyzers
	case *v1beta3.Preflight:
		analyzers = spec.Spec.Analyzers
	case *v1beta3.SupportBundle:
		analyzers = spec.Spec.Analyzers
	}
	if err := v1beta2.DefaultClusterResourceScopes(doc, analyzers); err != nil {
		return nil, gvk, err
	}
	return obj, gvk, nil
}
