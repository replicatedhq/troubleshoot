// Package preflight combines native v1beta3 preflight specs.
package preflight

import (
	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
)

// ConcatPreflightSpec appends source's checks to target's checks. The first
// non-nil preflight supplies the metadata, URI, and upload destination. The
// result owns its data independently of both inputs.
func ConcatPreflightSpec(target, source *v1beta3.Preflight) *v1beta3.Preflight {
	if target == nil {
		return source.DeepCopy()
	}
	out := target.DeepCopy()
	if source != nil {
		additions := source.Spec.DeepCopy()
		out.Spec.Collectors = append(out.Spec.Collectors, additions.Collectors...)
		out.Spec.RemoteCollectors = append(out.Spec.RemoteCollectors, additions.RemoteCollectors...)
		out.Spec.Analyzers = append(out.Spec.Analyzers, additions.Analyzers...)
	}
	return out
}
