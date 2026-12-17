package loader

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/internal/util"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	troubleshootv1beta3 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
	"github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

var decoder runtime.Decoder
var redactorDecoder runtime.Decoder

// Only consult the declaration when invalid YAML prevents reading TypeMeta.
// An unkeyed Secret can also contain binary data or arbitrary templates.
var redactorDeclaration = regexp.MustCompile(`(?m)(?:^|[,{])\s*(?:---\s+)?["']?(?:kind["']?\s*:\s*["']?Redactor\b|(?:redactor-spec|builtinRedactors|redactors)["']?\s*:)`)

// ErrInvalidRedactor marks failures that must not be treated as an optional
// spec when the caller is collecting a bundle with explicit redaction rules.
var ErrInvalidRedactor = errors.New("invalid Redactor input")

func redactorError(document int, reason string) error {
	// A decode error or the raw document can contain the literal being masked.
	return types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
		errors.Wrapf(ErrInvalidRedactor, "document %d: %s", document, reason))
}

func init() {
	// Allow serializing Secrets and ConfigMaps
	_ = v1.AddToScheme(scheme.Scheme)
	// Ensure v1beta3 Troubleshoot types are registered for decoding
	_ = troubleshootv1beta3.AddToScheme(scheme.Scheme)
	decoder = scheme.Codecs.UniversalDeserializer()
	// These versions share the same Redactor fields. Decode the original
	// bytes so a conversion through a map cannot hide duplicate keys.
	redactors := runtime.NewScheme()
	for _, gv := range []schema.GroupVersion{
		troubleshootv1beta2.SchemeGroupVersion, troubleshootv1beta3.SchemeGroupVersion,
		{Group: "troubleshoot.replicated.com", Version: "v1beta1"},
		{Group: "troubleshoot.replicated.com", Version: "v1beta2"}, // legacy --dry-run
	} {
		redactors.AddKnownTypes(gv, &troubleshootv1beta2.Redactor{})
	}
	redactorDecoder = serializer.NewCodecFactory(redactors, serializer.EnableStrict).UniversalDeserializer()
}

// Inspect just the kind before decoding. Unrelated resources may have any
// shape for fields such as data and stringData.
type parsedDoc struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
}

func (d parsedDoc) isTroubleshootGroup() bool {
	group, _, _ := strings.Cut(d.APIVersion, "/")
	return group == "troubleshoot.sh" || group == "troubleshoot.replicated.com"
}

// A document missing its type metadata can still contain custom rules.
// Inspect the actual spec keys so unrelated templates and comments are ignored.
func hasRedactorFields(doc string) bool {
	var fields struct {
		Spec map[string]json.RawMessage `json:"spec"`
	}
	return yaml.Unmarshal([]byte(doc), &fields) == nil &&
		(fields.Spec["redactors"] != nil || fields.Spec["builtinRedactors"] != nil)
}

type LoadOptions struct {
	RawSpecs []string
	RawSpec  string

	// Strict fails on the first invalid document. Otherwise invalid documents
	// are generally skipped. See PreflightsOnly for the empty-result case.
	Strict bool

	// StrictRedactors rejects unreadable YAML and invalid Redactors in
	// explicitly supplied bundles without enforcing strict decoding for
	// other kinds. Discovery and preflight loading remain best effort.
	StrictRedactors bool

	// Client is the kubernetes client used for resolving v1beta3 StringOrValueFrom fields
	// If not provided, v1beta3 specs with secretKeyRef will fail to load
	Client kubernetes.Interface

	// Namespace is the default namespace for resolving v1beta3 secret references
	// Defaults to "default" if not provided
	Namespace string

	// PreflightsOnly loads application preflights into PreflightDocuments
	// and host preflights into HostPreflightsV1Beta2. Database references
	// remain unresolved until execution. If a v1beta3 Preflight fails to
	// convert or decode and no preflight loads, the loader returns a spec
	// error even in non-strict mode.
	PreflightsOnly bool
}

// TODO: Additional requirements needed in this package
// * Downloading specs from remote locations e.g oci, s3, http etc
// 	 * Remote connection error handing
//   * Support various auth methods
//   * Retry logic and how to handle timeouts
// * Support for loading specs from paths e.g directory, file, stdin, tarballs, zips etc
// * Support for loading specs from a kubernetes cluster - concrete use case of remote location

// LoadSpecs takes sources to load specs from and returns a TroubleshootKinds object
// that contains all the parsed troubleshoot specs.
//
// The fetched specs should be yaml documents. The documents can be multidoc yamls
// separated by "---" which get split and parsed one at a time. All troubleshoot
// specs are extracted from the documents and returned in a TroubleshootKinds object.
//
// If Secrets or ConfigMaps are found, they are parsed and the support bundle, redactor
// or preflight spec extracted from them. All other yaml documents will be ignored.
//
// See LoadOptions.Strict and LoadOptions.PreflightsOnly for invalid documents.
func LoadSpecs(ctx context.Context, opt LoadOptions) (*TroubleshootKinds, error) {
	opt.RawSpecs = append(opt.RawSpecs, opt.RawSpec)

	// Default namespace to "default" if not provided
	namespace := opt.Namespace
	if namespace == "" {
		namespace = "default"
	}

	l := specLoader{
		strict:          opt.Strict,
		strictRedactors: opt.StrictRedactors,
		client:          opt.Client,
		namespace:       namespace,
		ctx:             ctx,
		preflightsOnly:  opt.PreflightsOnly,
	}

	return l.loadFromStrings(opt.RawSpecs...)
}

type TroubleshootKinds struct {
	AnalyzersV1Beta2        []troubleshootv1beta2.Analyzer
	CollectorsV1Beta2       []troubleshootv1beta2.Collector
	HostCollectorsV1Beta2   []troubleshootv1beta2.HostCollector
	HostPreflightsV1Beta2   []troubleshootv1beta2.HostPreflight
	PreflightsV1Beta2       []troubleshootv1beta2.Preflight
	PreflightDocuments      []PreflightDocument
	SkippedPreflights       error `json:"-" yaml:"-"` // Sanitized errors for checks skipped during loading.
	RedactorsV1Beta2        []troubleshootv1beta2.Redactor
	RemoteCollectorsV1Beta2 []troubleshootv1beta2.RemoteCollector
	SupportBundlesV1Beta2   []troubleshootv1beta2.SupportBundle

	// Ignore extra fields on legacy inputs, but reject them when any source
	// disables built-ins. A misspelled rule could otherwise expose a value.
	redactorFieldErr error
}

// PreflightDocument holds one application preflight in input order. Exactly
// one version is set. Keeping both versions in one list preserves which spec
// supplies the name and the order of collectors when documents are combined.
type PreflightDocument struct {
	V1Beta2    *troubleshootv1beta2.Preflight
	V1Beta3    *troubleshootv1beta3.Preflight
	InvalidURI error // A malformed PostgreSQL URI was cleared for per-check reporting.
}

func (doc PreflightDocument) MarshalJSON() ([]byte, error) {
	if doc.V1Beta3 != nil {
		return json.Marshal(doc.V1Beta3)
	}
	return json.Marshal(doc.V1Beta2)
}

func (kinds *TroubleshootKinds) IsEmpty() bool {
	return kinds.Len() == 0
}

func (kinds *TroubleshootKinds) Len() int {
	return len(kinds.AnalyzersV1Beta2) +
		len(kinds.CollectorsV1Beta2) +
		len(kinds.HostCollectorsV1Beta2) +
		len(kinds.HostPreflightsV1Beta2) +
		len(kinds.PreflightsV1Beta2) +
		len(kinds.PreflightDocuments) +
		len(kinds.RedactorsV1Beta2) +
		len(kinds.RemoteCollectorsV1Beta2) +
		len(kinds.SupportBundlesV1Beta2)
}

func (kinds *TroubleshootKinds) Add(other *TroubleshootKinds) {
	kinds.AnalyzersV1Beta2 = append(kinds.AnalyzersV1Beta2, other.AnalyzersV1Beta2...)
	kinds.CollectorsV1Beta2 = append(kinds.CollectorsV1Beta2, other.CollectorsV1Beta2...)
	kinds.HostCollectorsV1Beta2 = append(kinds.HostCollectorsV1Beta2, other.HostCollectorsV1Beta2...)
	kinds.HostPreflightsV1Beta2 = append(kinds.HostPreflightsV1Beta2, other.HostPreflightsV1Beta2...)
	kinds.PreflightsV1Beta2 = append(kinds.PreflightsV1Beta2, other.PreflightsV1Beta2...)
	kinds.PreflightDocuments = append(kinds.PreflightDocuments, other.PreflightDocuments...)
	kinds.SkippedPreflights = stderrors.Join(kinds.SkippedPreflights, other.SkippedPreflights)
	kinds.RedactorsV1Beta2 = append(kinds.RedactorsV1Beta2, other.RedactorsV1Beta2...)
	kinds.redactorFieldErr = stderrors.Join(kinds.redactorFieldErr, other.redactorFieldErr)
	kinds.RemoteCollectorsV1Beta2 = append(kinds.RemoteCollectorsV1Beta2, other.RemoteCollectorsV1Beta2...)
	kinds.SupportBundlesV1Beta2 = append(kinds.SupportBundlesV1Beta2, other.SupportBundlesV1Beta2...)
}

// ToYaml returns a yaml document/multi-doc of all the parsed specs
// This function utilises reflection to iterate over all the fields
// of the TroubleshootKinds object then marshals them to yaml.
func (kinds *TroubleshootKinds) ToYaml() (string, error) {
	rawList := []string{}
	obj := reflect.ValueOf(*kinds)

	for i := 0; i < obj.NumField(); i++ {
		field := obj.Field(i)
		if field.Kind() != reflect.Slice {
			continue
		}

		// skip empty slices to avoid empty yaml documents
		for count := 0; count < field.Len(); count++ {
			val := field.Index(count)
			yamlOut, err := yaml.Marshal(val.Interface())
			if err != nil {
				return "", err
			}
			rawList = append(rawList, string(yamlOut))
		}
	}

	return strings.Join(rawList, "---\n"), nil
}

func NewTroubleshootKinds() *TroubleshootKinds {
	return &TroubleshootKinds{}
}

type specLoader struct {
	strict          bool
	strictRedactors bool
	client          kubernetes.Interface
	namespace       string
	ctx             context.Context
	preflightsOnly  bool
	redactorsOnly   bool
}

// LoadRedactors uses the same document and wrapper handling as collection,
// without resolving references or running validation for unrelated kinds.
func LoadRedactors(docs ...string) (*TroubleshootKinds, error) {
	l := specLoader{strictRedactors: true, redactorsOnly: true}
	return l.loadFromStrings(docs...)
}

// AddRedactorSource requires a Redactor in each explicit input. Keep its
// display name on errors that only become relevant after merging exclusions.
func (k *TroubleshootKinds) AddRedactorSource(name string, docs ...string) error {
	source, err := LoadRedactors(docs...)
	if err != nil {
		return errors.Wrap(err, name)
	}
	if len(source.RedactorsV1Beta2) == 0 {
		return types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
			errors.Wrap(ErrInvalidRedactor, name+": expected a Redactor spec"))
	}
	source.redactorFieldErr = errors.Wrap(source.redactorFieldErr, name)
	k.Add(source)
	return nil
}

// AddUpstreamRedactors appends custom rules after all explicit rules.
// A referenced bundle cannot disable built-ins.
func (k *TroubleshootKinds) AddUpstreamRedactors(other *TroubleshootKinds) {
	for _, r := range other.RedactorsV1Beta2 {
		r.Spec.BuiltinRedactors = nil
		k.RedactorsV1Beta2 = append(k.RedactorsV1Beta2, r)
	}
	k.redactorFieldErr = stderrors.Join(k.redactorFieldErr, other.redactorFieldErr)
}

// MergedRedactor preserves the first object's metadata and the order of rules.
// An exclusion may depend on a custom rule in another document or source.
func (k *TroubleshootKinds) MergedRedactor() (*troubleshootv1beta2.Redactor, error) {
	if len(k.RedactorsV1Beta2) == 0 {
		return nil, nil
	}
	r := k.RedactorsV1Beta2[0].DeepCopy()
	for _, next := range k.RedactorsV1Beta2[1:] {
		r.Spec.AppendRules(next.Spec)
	}
	if b := r.Spec.BuiltinRedactors; b != nil && len(b.ExcludeFiles) > 0 && k.redactorFieldErr != nil {
		return nil, k.redactorFieldErr
	}
	return r, nil
}

// loadFromStrings accepts a list of strings (exploded) which should be yaml documents
func (l *specLoader) loadFromStrings(rawSpecs ...string) (*TroubleshootKinds, error) {
	splitdocs := []string{}
	multiRawDocs := []string{}

	// 1. First split multidoc yaml documents.
	for _, rawSpec := range rawSpecs {
		multiRawDocs = append(multiRawDocs, util.SplitYAML(rawSpec)...)
	}

	// 2. Go through each document to see if it is a configmap, secret or troubleshoot kind
	// For secrets and configmaps, extract support bundle, redactor or preflight specs
	// For troubleshoot kinds, pass them through
	for index, rawDoc := range multiRawDocs {
		if rawDoc == "" {
			continue
		}

		var parsed parsedDoc

		err := yaml.Unmarshal([]byte(rawDoc), &parsed)
		if err != nil {
			if l.strictRedactors && redactorDeclaration.MatchString(rawDoc) {
				return nil, redactorError(index+1, "check YAML syntax and document fields")
			}
			if !l.strict {
				continue
			}
			return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Wrapf(err, "failed to parse yaml: '%s'", string(rawDoc)))
		}

		if isConfigMap(parsed) || isSecret(parsed) {
			// Extract specs from configmap or secret
			obj, _, err := decoder.Decode([]byte(rawDoc), nil, nil)
			if err != nil {
				if l.strictRedactors && (strings.Contains(rawDoc, constants.RedactorKey) || strings.Contains(rawDoc, constants.SupportBundleKey)) {
					return nil, redactorError(index+1, "cannot decode Secret or ConfigMap")
				}
				if !l.strict {
					continue
				}
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
					errors.Wrapf(err, "failed to decode raw spec: '%s'", string(rawDoc)),
				)
			}

			// 3. Extract the raw troubleshoot specs
			switch v := obj.(type) {
			case *v1.ConfigMap:
				splitdocs = append(splitdocs, specsFromData(v.Data)...)
			case *v1.Secret:
				splitdocs = append(splitdocs, specsFromData(v.Data)...)
				splitdocs = append(splitdocs, specsFromData(v.StringData)...)
			default:
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("%T type is not a Secret or ConfigMap", v))
			}
		} else if parsed.APIVersion == constants.Troubleshootv1beta3Kind ||
			parsed.APIVersion == constants.Troubleshootv1beta2Kind ||
			parsed.APIVersion == constants.Troubleshootv1beta1Kind ||
			(l.strictRedactors && (parsed.Kind == "Redactor" || parsed.APIVersion == "")) {
			// Validate direct and wrapped Redactors together, including incomplete headers.
			splitdocs = append(splitdocs, rawDoc)
		} else {
			klog.V(2).Infof("Skip loading %q kind", parsed.Kind)
		}
	}

	// 4. Then load the specs into the kinds struct
	return l.loadFromSplitDocs(splitdocs)
}

func (l *specLoader) loadFromSplitDocs(splitdocs []string) (*TroubleshootKinds, error) {
	kinds := NewTroubleshootKinds()

	for index, doc := range splitdocs {
		// Check if this is a v1beta3 spec
		parsed := &parsedDoc{}
		err := yaml.Unmarshal([]byte(doc), &parsed)
		if err != nil && l.strictRedactors && redactorDeclaration.MatchString(doc) {
			return nil, redactorError(index+1, "check YAML syntax and document fields")
		}
		if parsed == nil {
			continue // Empty document or comment.
		}
		// Helm output can include support bundles alongside preflights. Avoid
		// resolving references or fetching additional specs for unrelated kinds.
		if err == nil && l.preflightsOnly && parsed.Kind != "Preflight" && parsed.Kind != "HostPreflight" {
			continue
		}
		if l.strictRedactors {
			if parsed.APIVersion == "" && parsed.Kind != "Redactor" {
				if hasRedactorFields(doc) {
					kinds.redactorFieldErr = redactorError(index+1, "check apiVersion and kind")
				}
				continue
			}
			if parsed.Kind == "Redactor" {
				if parsed.APIVersion != "" && !parsed.isTroubleshootGroup() {
					continue // A different API group can define its own Redactor.
				}
				obj, _, err := redactorDecoder.Decode([]byte(doc), nil, nil)
				if runtime.IsStrictDecodingError(err) {
					// Kubernetes still returns the object with known fields populated.
					kinds.redactorFieldErr = redactorError(index+1, "check field names and duplicate keys")
				} else if err != nil {
					return nil, redactorError(index+1, "check apiVersion and field types")
				}
				r, ok := obj.(*troubleshootv1beta2.Redactor)
				if !ok {
					return nil, redactorError(index+1, "expected Redactor")
				}
				r.APIVersion = constants.Troubleshootv1beta2Kind
				kinds.RedactorsV1Beta2 = append(kinds.RedactorsV1Beta2, *r)
				continue
			}
			// Reject a typo in a Troubleshoot kind when using exclusions, but
			// leave valid unrelated documents to their own loaders.
			if parsed.isTroubleshootGroup() && !scheme.Scheme.Recognizes(troubleshootv1beta2.SchemeGroupVersion.WithKind(parsed.Kind)) {
				kinds.redactorFieldErr = redactorError(index+1, "check kind")
			}
			if l.redactorsOnly {
				continue
			}
		}
		if err == nil && parsed.APIVersion == constants.Troubleshootv1beta3Kind {
			// Only handle v1beta3 SupportBundle specially (to resolve valueFrom and convert)
			if parsed.Kind == "SupportBundle" {
				if err := l.loadV1Beta3Spec(doc, kinds); err != nil {
					// Always surface v1beta3 SupportBundle errors so users get actionable guidance
					return nil, err
				}
				// handled as support bundle; move to next doc
				continue
			}
			// For other v1beta3 kinds (e.g., Preflight), fall through to the generic
			// v1beta3->v1beta2 conversion path below to preserve prior behavior.
		}

		v3Preflight := l.preflightsOnly && parsed.APIVersion == constants.Troubleshootv1beta3Kind && parsed.Kind == "Preflight"
		converted, err := docrewrite.ConvertToV1Beta2([]byte(doc))
		var obj runtime.Object
		var invalidURI error
		if err != nil {
			if v3Preflight {
				err = errors.Errorf("invalid v1beta3 Preflight in Troubleshoot document %d: cannot convert to v1beta2, check the spelling and case of apiVersion and the rendered YAML", index+1)
			} else if l.strict {
				err = errors.Wrapf(err, "failed to convert doc to troubleshoot.sh/v1beta2 kind: '\n%s'", doc)
			}
		} else {
			obj, _, err = decoder.Decode(converted, nil, nil)
			// Preserve the legacy path for scalar-only preflights. Decode
			// references without looking up their values until execution.
			if err != nil && v3Preflight {
				obj, _, err = decoder.Decode([]byte(doc), nil, nil)
				if err != nil {
					err = describePreflightDecodeError(index+1, err)
				}
			} else if err != nil && l.strict {
				err = errors.Wrapf(err, "failed to decode '%s'", converted)
			}
		}
		if err != nil && !l.strict && v3Preflight && converted != nil {
			if recovered := recoverPostgresURIs(doc); recovered != nil {
				obj, invalidURI, err = recovered, err, nil
			}
		}
		if err != nil {
			if v3Preflight {
				kinds.SkippedPreflights = stderrors.Join(kinds.SkippedPreflights, err)
			}
			if l.strict {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
			}
			continue
		}

		switch spec := obj.(type) {
		case *troubleshootv1beta2.Analyzer:
			kinds.AnalyzersV1Beta2 = append(kinds.AnalyzersV1Beta2, *spec)
		case *troubleshootv1beta2.Collector:
			kinds.CollectorsV1Beta2 = append(kinds.CollectorsV1Beta2, *spec)
		case *troubleshootv1beta2.HostCollector:
			kinds.HostCollectorsV1Beta2 = append(kinds.HostCollectorsV1Beta2, *spec)
		case *troubleshootv1beta2.HostPreflight:
			kinds.HostPreflightsV1Beta2 = append(kinds.HostPreflightsV1Beta2, *spec)
		case *troubleshootv1beta3.Preflight:
			spec.Spec.Collectors = nonNilItems(spec.Spec.Collectors)
			spec.Spec.Analyzers = nonNilItems(spec.Spec.Analyzers)
			kinds.PreflightDocuments = append(kinds.PreflightDocuments, PreflightDocument{V1Beta3: spec, InvalidURI: invalidURI})
		case *troubleshootv1beta2.Preflight:
			if l.preflightsOnly {
				spec.Spec.Collectors = nonNilItems(spec.Spec.Collectors)
				spec.Spec.Analyzers = nonNilItems(spec.Spec.Analyzers)
				kinds.PreflightDocuments = append(kinds.PreflightDocuments, PreflightDocument{V1Beta2: spec})
			} else {
				kinds.PreflightsV1Beta2 = append(kinds.PreflightsV1Beta2, *spec)
			}
		case *troubleshootv1beta2.Redactor:
			kinds.RedactorsV1Beta2 = append(kinds.RedactorsV1Beta2, *spec)
		case *troubleshootv1beta2.RemoteCollector:
			kinds.RemoteCollectorsV1Beta2 = append(kinds.RemoteCollectorsV1Beta2, *spec)
		case *troubleshootv1beta2.SupportBundle:
			kinds.SupportBundlesV1Beta2 = append(kinds.SupportBundlesV1Beta2, *spec)
		default:
			return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("unknown troubleshoot kind %T", obj))
		}
	}

	// Let unrelated preflights run, but don't turn a malformed preflight
	// into a successful run with no checks.
	if kinds.SkippedPreflights != nil && kinds.IsEmpty() {
		return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, kinds.SkippedPreflights)
	}

	klog.V(2).Infof("Loaded %d troubleshoot specs successfully", kinds.Len())

	return kinds, nil
}

// Retry only when clearing malformed PostgreSQL URIs makes the whole
// document valid. The empty URI follows the normal per-check failure path.
func recoverPostgresURIs(doc string) *troubleshootv1beta3.Preflight {
	var raw map[string]any
	if yaml.Unmarshal([]byte(doc), &raw) != nil {
		return nil
	}
	spec, _ := raw["spec"].(map[string]any)
	collectors, _ := spec["collectors"].([]any)
	changed := false
	for _, item := range collectors {
		collector, _ := item.(map[string]any)
		pg, _ := collector["postgres"].(map[string]any)
		data, err := json.Marshal(pg["uri"])
		if err == nil && json.Unmarshal(data, &troubleshootv1beta3.StringOrValueFrom{}) != nil {
			pg["uri"] = ""
			changed = true
		}
	}
	if !changed {
		return nil
	}
	data, err := json.Marshal(raw)
	var recovered troubleshootv1beta3.Preflight
	if err != nil || json.Unmarshal(data, &recovered) != nil {
		return nil
	}
	return &recovered
}

// A conditional template can leave a null list entry. Skip these before
// validation and collection, which expect concrete checks.
func nonNilItems[T any](items []*T) []*T {
	return slices.DeleteFunc(items, func(item *T) bool { return item == nil })
}

func describePreflightDecodeError(document int, err error) error {
	// Decoder error text and the rendered document can include literal
	// credentials. Use only the schema field, when available, and the position.
	var typeError *json.UnmarshalTypeError
	if errors.As(err, &typeError) && typeError.Field != "" {
		return errors.Errorf("invalid v1beta3 Preflight in Troubleshoot document %d: check the type of %q", document, typeError.Field)
	}
	return errors.Errorf("invalid v1beta3 Preflight in Troubleshoot document %d: check the rendered field names and types", document)
}

// loadV1Beta3Spec handles loading and resolving v1beta3 specs
func (l *specLoader) loadV1Beta3Spec(doc string, kinds *TroubleshootKinds) error {
	// Unmarshal to v1beta3 types
	obj, _, err := decoder.Decode([]byte(doc), nil, nil)
	if err != nil {
		return types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
			errors.Wrapf(err, "failed to decode v1beta3 spec: '%s'", doc),
		)
	}

	switch v3spec := obj.(type) {
	case *troubleshootv1beta3.SupportBundle:
		// Resolve secrets and convert to v1beta2
		requiresClient := v1beta3SpecRequiresClient(&v3spec.Spec)
		if requiresClient && l.client == nil {
			return types.NewExitCodeError(
				constants.EXIT_CODE_SPEC_ISSUES,
				errors.New("kubernetes client required"),
			)
		}

		v2spec, err := troubleshootv1beta3.ConvertToV1Beta2WithResolution(l.ctx, &v3spec.Spec, l.client, l.namespace)
		if err != nil {
			// When secret/configmap references are present, show a clear guidance message
			// instead of leaking underlying RBAC or lookup errors.
			if requiresClient {
				return types.NewExitCodeError(
					constants.EXIT_CODE_SPEC_ISSUES,
					errors.New("this v1beta3 SupportBundle uses secret/configmap references and must be run in a cluster"),
				)
			}
			return types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
				errors.Wrap(err, "failed to resolve and convert v1beta3 support bundle spec"),
			)
		}

		// Create v1beta2 support bundle
		v2bundle := troubleshootv1beta2.SupportBundle{
			TypeMeta:   v3spec.TypeMeta,
			ObjectMeta: v3spec.ObjectMeta,
			Spec:       *v2spec,
		}
		// Update apiVersion to v1beta2
		v2bundle.APIVersion = constants.Troubleshootv1beta2Kind
		kinds.SupportBundlesV1Beta2 = append(kinds.SupportBundlesV1Beta2, v2bundle)

	// TODO: Add other v1beta3 types as they are implemented
	default:
		return types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES,
			errors.Errorf("unsupported v1beta3 kind: %T", v3spec),
		)
	}

	return nil
}

// v1beta3SpecRequiresClient returns true if the v1beta3 spec contains any
// StringOrValueFrom references that require fetching from the cluster.
func v1beta3SpecRequiresClient(spec *troubleshootv1beta3.SupportBundleSpec) bool {
	if spec == nil || spec.Collectors == nil {
		return false
	}

	for _, c := range spec.Collectors {
		if c == nil {
			continue
		}

		// Database collectors
		if c.Postgres.RequiresClient() || c.Mysql.RequiresClient() || c.Mssql.RequiresClient() || c.Redis.RequiresClient() || c.ClickHouse.RequiresClient() {
			return true
		}
	}

	return false
}

func isSecret(parsedDocHead parsedDoc) bool {
	if parsedDocHead.Kind == "Secret" && parsedDocHead.APIVersion == "v1" {
		return true
	}

	return false
}

func isConfigMap(parsedDocHead parsedDoc) bool {
	if parsedDocHead.Kind == "ConfigMap" && parsedDocHead.APIVersion == "v1" {
		return true
	}

	return false
}

func specsFromData[T string | []byte](data map[string]T) []string {
	keys := []string{constants.SupportBundleKey, constants.RedactorKey, constants.PreflightKey, constants.PreflightKey2}
	var docs []string
	for _, key := range keys {
		if value, ok := data[key]; ok {
			docs = append(docs, util.SplitYAML(string(value))...)
		}
	}
	return docs
}
