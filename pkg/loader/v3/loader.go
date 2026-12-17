// Package loader loads v1beta3 Troubleshoot documents into native Go types.
package loader

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/klog/v2"
)

var decoder = newDecoder()

func newDecoder() runtime.Decoder {
	scheme := runtime.NewScheme()
	if err := v1beta3.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	return serializer.NewCodecFactory(scheme).UniversalDeserializer()
}

// TroubleshootKinds contains the loaded v1beta3 specs in document order within each kind.
type TroubleshootKinds struct {
	Analyzers        []v1beta3.Analyzer
	Collectors       []v1beta3.Collector
	HostCollectors   []v1beta3.HostCollector
	HostPreflights   []v1beta3.HostPreflight
	Preflights       []v1beta3.Preflight
	Redactors        []v1beta3.Redactor
	RemoteCollectors []v1beta3.RemoteCollector
	SupportBundles   []v1beta3.SupportBundle
}

// LoadOptions controls how LoadSpecsWithOptions handles document errors.
type LoadOptions struct {
	// Strict returns the first document error. By default errors are logged and loading continues.
	Strict bool
}

// LoadSpecs reads rendered v1beta3 documents, including specs stored in Kubernetes
// Secrets and ConfigMaps. It ignores unrecognized kinds and versions. References
// inside specs are retained for the caller to resolve at execution time.
// Document errors are logged and loading continues.
func LoadSpecs(rawSpecs ...string) (*TroubleshootKinds, error) {
	return LoadSpecsWithOptions(LoadOptions{}, rawSpecs...)
}

// LoadSpecsWithOptions loads the same documents as LoadSpecs with the given options.
func LoadSpecsWithOptions(options LoadOptions, rawSpecs ...string) (*TroubleshootKinds, error) {
	kinds := &TroubleshootKinds{}
	for i, raw := range rawSpecs {
		if err := kinds.load(raw, true, options.Strict, fmt.Sprintf("input %d", i+1)); err != nil {
			return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
		}
	}
	return kinds, nil
}

func (k *TroubleshootKinds) load(raw string, allowWrappers, strict bool, source string) error {
	reader := k8syaml.NewYAMLReader(bufio.NewReader(strings.NewReader(raw)))
	for document := 1; ; document++ {
		data, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			err = fmt.Errorf("%s: read document %d: %w", source, document, err)
		} else {
			err = k.loadDocument(data, allowWrappers, strict, fmt.Sprintf("%s: decode document %d", source, document))
		}
		if err != nil {
			if strict {
				return err
			}
			klog.Warning(err)
		}
	}
}

func (k *TroubleshootKinds) loadDocument(data []byte, allowWrappers, strict bool, source string) error {
	obj, _, err := docrewrite.Decode(decoder, data)
	switch {
	case runtime.IsNotRegisteredError(err), runtime.IsMissingKind(err), runtime.IsMissingVersion(err):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", source, err)
	}

	switch spec := obj.(type) {
	case *v1beta3.Analyzer:
		k.Analyzers = append(k.Analyzers, *spec)
	case *v1beta3.Collector:
		k.Collectors = append(k.Collectors, *spec)
	case *v1beta3.HostCollector:
		k.HostCollectors = append(k.HostCollectors, *spec)
	case *v1beta3.HostPreflight:
		k.HostPreflights = append(k.HostPreflights, *spec)
	case *v1beta3.Preflight:
		k.Preflights = append(k.Preflights, *spec)
	case *v1beta3.Redactor:
		k.Redactors = append(k.Redactors, *spec)
	case *v1beta3.RemoteCollector:
		k.RemoteCollectors = append(k.RemoteCollectors, *spec)
	case *v1beta3.SupportBundle:
		k.SupportBundles = append(k.SupportBundles, *spec)
	case *corev1.ConfigMap:
		if allowWrappers {
			return loadEmbedded(k, spec.Data, strict, source)
		}
	case *corev1.Secret:
		if allowWrappers {
			if err := loadEmbedded(k, spec.Data, strict, source); err != nil {
				return err
			}
			return loadEmbedded(k, spec.StringData, strict, source)
		}
	}
	return nil
}

func loadEmbedded[T string | []byte](k *TroubleshootKinds, data map[string]T, strict bool, source string) error {
	for _, key := range []string{constants.SupportBundleKey, constants.RedactorKey, constants.PreflightKey, constants.PreflightKey2} {
		if spec, ok := data[key]; ok {
			if err := k.load(string(spec), false, strict, fmt.Sprintf("%s: embedded spec %q", source, key)); err != nil {
				return err
			}
		}
	}
	return nil
}
