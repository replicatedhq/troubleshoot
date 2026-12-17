package supportbundle

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/internal/util"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	"github.com/replicatedhq/troubleshoot/pkg/httputil"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/replicatedhq/troubleshoot/pkg/oci"
	"github.com/replicatedhq/troubleshoot/pkg/specs"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// loadFromSecret is a package-level hook so tests can stub out cluster access.
var loadFromSecret = specs.LoadFromSecret

// GetSupportBundleFromURI downloads and parses a support bundle from a URI and returns a SupportBundle object
func GetSupportBundleFromURI(bundleURI string) (*troubleshootv1beta2.SupportBundle, error) {
	bundle, _, err := loadBundleDocuments(bundleURI)
	return bundle, err
}

func loadBundleDocuments(bundleURI string) (*troubleshootv1beta2.SupportBundle, *troubleshootv1beta2.Redactor, error) {
	content, err := LoadSupportBundleSpec(bundleURI)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to load collector spec")
	}
	docs := util.SplitYAML(string(content))
	bundle, err := ParseSupportBundle([]byte(docs[0]), false)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to parse collector")
	}
	rules, err := parseRedactorDocuments(docs[1:])
	if err != nil {
		return nil, nil, err
	}
	if rules == nil {
		rules = &troubleshootv1beta2.Redactor{}
	}
	bundle, upstreamDocs := resolveBundleURI(bundle)
	upstream, err := parseRedactorDocuments(upstreamDocs)
	if err != nil {
		return nil, nil, errors.Wrap(err, "invalid upstream redaction rules")
	}
	if upstream != nil {
		// Only explicitly supplied specs may disable built-in redaction.
		rules.Spec.Redactors = append(rules.Spec.Redactors, upstream.Spec.Redactors...)
	}
	return bundle, rules, nil
}

// Follow one reference and keep the documents accompanying the selected
// bundle. A failure to load the bundle retains the original fallback.
func resolveBundleURI(bundle *troubleshootv1beta2.SupportBundle) (*troubleshootv1beta2.SupportBundle, []string) {
	if bundle.Spec.Uri == "" {
		return bundle, nil
	}
	content, err := LoadSupportBundleSpec(bundle.Spec.Uri)
	if err != nil {
		klog.Errorf("failed to load upstream supportbundle, falling back")
		return bundle, nil
	}
	docs := util.SplitYAML(string(content))
	upstream, err := ParseSupportBundle([]byte(docs[0]), false)
	if err != nil {
		klog.Errorf("failed to parse upstream supportbundle, falling back")
		return bundle, nil
	}
	return upstream, docs[1:]
}

// ParseSupportBundle parses a support bundle from a byte array into a SupportBundle object
func ParseSupportBundle(doc []byte, followURI bool) (*troubleshootv1beta2.SupportBundle, error) {
	doc, err := docrewrite.ConvertToV1Beta2(doc)
	if err != nil {
		return nil, errors.Wrap(err, "failed to convert to v1beta2")
	}

	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, _, err := decode(doc, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse document")
	}

	// parse doc and detect if it's a SupportBundle type,
	// if it's a Collector type, convert it to a SupportBundle

	collector, ok := obj.(*troubleshootv1beta2.Collector)
	if ok {
		supportBundle := troubleshootv1beta2.SupportBundle{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "troubleshoot.sh/v1beta2",
				Kind:       "SupportBundle",
			},
			ObjectMeta: collector.ObjectMeta,
			Spec: troubleshootv1beta2.SupportBundleSpec{
				Collectors:      collector.Spec.Collectors,
				HostCollectors:  collector.Spec.HostCollectors,
				Analyzers:       []*troubleshootv1beta2.Analyze{},
				HostAnalyzers:   []*troubleshootv1beta2.HostAnalyze{},
				AfterCollection: collector.Spec.AfterCollection,
			},
		}

		return &supportBundle, nil
	}

	supportBundle, ok := obj.(*troubleshootv1beta2.SupportBundle)
	if ok {
		if followURI {
			supportBundle, _ = resolveBundleURI(supportBundle)
		}
		return supportBundle, nil
	}

	return nil, errors.New("spec was not parseable as a troubleshoot kind")
}

// ParseSupportBundle parses a support bundle from a byte array into a SupportBundle object
// We will deprecate this in favour of use loader.LoadSpecs once the new API is stable
func ParseSupportBundleFromDoc(doc []byte) (*troubleshootv1beta2.SupportBundle, error) {
	return ParseSupportBundle(doc, true)
}

// GetRedactorFromURI parses a redactor from a URI into a Redactor object
// We will deprecate this in favour of use loader.LoadSpecs once the new API is stable
func GetRedactorFromURI(redactorURI string) (*troubleshootv1beta2.Redactor, error) {
	redactorContent, err := LoadRedactorSpec(redactorURI)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to load redactor spec %s", redactorURI)
	}

	redactor, err := parseRedactorDocuments(util.SplitYAML(string(redactorContent)))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to parse redactor from doc")
	}
	if redactor == nil {
		return nil, fmt.Errorf("%s is not a troubleshootv1beta2 redactor type", redactorURI)
	}

	return redactor, nil
}

// GetRedactorsFromURIs returns only custom rules. Use GetRedactorSpecFromURIs
// to preserve built-in redactor configuration as well.
func GetRedactorsFromURIs(redactorURIs []string) ([]*troubleshootv1beta2.Redact, error) {
	spec, err := GetRedactorSpecFromURIs(redactorURIs)
	if err != nil {
		return nil, err
	}
	return spec.Redactors, nil
}

// GetRedactorSpecFromURIs combines redaction rules in URI order.
func GetRedactorSpecFromURIs(redactorURIs []string) (troubleshootv1beta2.RedactorSpec, error) {
	spec := troubleshootv1beta2.RedactorSpec{Redactors: []*troubleshootv1beta2.Redact{}}
	for _, uri := range redactorURIs {
		r, err := GetRedactorFromURI(uri)
		if err != nil {
			return troubleshootv1beta2.RedactorSpec{}, err
		}
		spec.AppendRules(r.Spec)
	}
	return spec, nil
}

func LoadSupportBundleSpec(arg string) ([]byte, error) {
	if strings.HasPrefix(arg, "secret/") {
		// format secret/namespace-name/secret-name
		pathParts := strings.Split(arg, "/")
		if len(pathParts) != 3 {
			return nil, errors.Errorf("secret path %s must have 3 components", arg)
		}

		spec, err := specs.LoadFromSecret(pathParts[1], pathParts[2], "support-bundle-spec")
		if err != nil {
			return nil, errors.Wrap(err, "failed to get spec from secret")
		}

		return spec, nil
	}

	return loadSpec(arg)
}

func LoadRedactorSpec(arg string) ([]byte, error) {
	if strings.HasPrefix(arg, "secret/") {
		// format secret/namespace-name/secret-name[/data-key]
		pathParts := strings.Split(arg, "/")
		if len(pathParts) > 4 {
			return nil, errors.Errorf("secret path %s must have at most 4 components", arg)
		}
		if len(pathParts) < 3 {
			return nil, errors.Errorf("secret path %s must have at least 3 components", arg)
		}

		dataKey := "redactor-spec"
		if len(pathParts) == 4 {
			dataKey = pathParts[3]
		}

		spec, err := loadFromSecret(pathParts[1], pathParts[2], dataKey)
		if err != nil {
			return nil, errors.Wrap(err, "failed to get spec from secret")
		}

		return spec, nil
	}

	if strings.HasPrefix(arg, "configmap/") {
		// format configmap/namespace-name/configmap-name[/data-key]
		pathParts := strings.Split(arg, "/")
		if len(pathParts) > 4 {
			return nil, errors.Errorf("configmap path %s must have at most 4 components", arg)
		}
		if len(pathParts) < 3 {
			return nil, errors.Errorf("configmap path %s must have at least 3 components", arg)
		}

		dataKey := "redactor-spec"
		if len(pathParts) == 4 {
			dataKey = pathParts[3]
		}

		spec, err := specs.LoadFromConfigMap(pathParts[1], pathParts[2], dataKey)
		if err != nil {
			return nil, errors.Wrap(err, "failed to get spec from configmap")
		}

		return spec, nil
	}

	spec, err := loadSpec(arg)
	if err != nil {
		return nil, errors.Wrap(err, "failed to load spec")
	}

	return spec, nil
}

func loadSpec(arg string) ([]byte, error) {
	var err error
	if _, err = os.Stat(arg); err == nil {
		b, err := os.ReadFile(arg)
		if err != nil {
			return nil, errors.Wrap(err, "read spec file")
		}

		return b, nil
	}

	u, err := url.Parse(arg)
	if err != nil {
		return nil, errors.Wrapf(err, "%s is not a valid URL (%s)", arg, err)
	}

	if u.Scheme == "oci" {
		content, err := oci.PullSupportBundleFromOCI(arg)
		if err != nil {
			if err == oci.ErrNoRelease {
				return nil, errors.Errorf("no release found for %s.\nCheck the oci:// uri for errors or contact the application vendor for support.", arg)
			}

			return nil, errors.Wrap(err, "pull from oci")
		}

		return content, nil
	}

	if !util.IsURL(arg) {
		return nil, fmt.Errorf("%s is not a URL and was not found", arg)
	}

	spec, err := loadSpecFromURL(arg)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get spec from URL")
	}
	return spec, nil
}

func loadSpecFromURL(arg string) ([]byte, error) {
	for {
		req, err := http.NewRequest("GET", arg, nil)
		if err != nil {
			return nil, errors.Wrap(err, "make request")
		}
		req.Header.Set("User-Agent", "Replicated_Troubleshoot/v1beta1")
		req.Header.Set("Bundle-Upload-Host", fmt.Sprintf("%s://%s", req.URL.Scheme, req.URL.Host))
		httpClient := httputil.GetHttpClient()
		resp, err := httpClient.Do(req)
		if err != nil {
			if shouldRetryRequest(err) {
				continue
			}
			return nil, errors.Wrap(err, "execute request")
		}

		// handle non 2xx http statuses
		// redirects appear to already be handled by the go http client
		// TODO: handle potential for redirect loops breaking this?
		if resp.StatusCode != 200 {
			return nil, errors.New("request returned non 200 response")
		}

		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, errors.Wrap(err, "read responce body")
		}

		return body, nil
	}
}

// ParseRedactorsFromDocs parses a slice of YAML docs and returns a slice of Redactors
// We will deprecate this in favour of use loader.LoadSpecs once the new API is stable
func ParseRedactorsFromDocs(docs []string) ([]*troubleshootv1beta2.Redact, error) {
	r, err := parseRedactorDocuments(docs)
	if err != nil || r == nil {
		return nil, err
	}
	return r.Spec.Redactors, nil
}

// Keep every Redactor in a multi-document input. A later document may
// contain the only custom rule protecting a file excluded by an earlier one.
func parseRedactorDocuments(docs []string) (*troubleshootv1beta2.Redactor, error) {
	var merged *troubleshootv1beta2.Redactor
	for i, doc := range docs {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		// Bundles may contain unrelated Kubernetes objects. Keep validation
		// for every Troubleshoot document, including misspelled kinds.
		var meta *metav1.TypeMeta
		if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
			return nil, errors.Errorf("failed to parse document %d: check the YAML syntax", i+1)
		}
		if meta == nil {
			continue // Empty documents can contain comments.
		}
		wrapper := meta.APIVersion == "v1" && (meta.Kind == "ConfigMap" || meta.Kind == "Secret")
		if meta.Kind != "Redactor" && !wrapper {
			if meta.APIVersion != "" && !strings.HasPrefix(meta.APIVersion, "troubleshoot.sh/") &&
				!strings.HasPrefix(meta.APIVersion, "troubleshoot.replicated.com/") {
				continue
			}
			if err := validateTroubleshootDocument([]byte(doc)); err != nil {
				return nil, errors.Errorf("failed to parse redactor from doc %d: check apiVersion and kind", i+1)
			}
			continue
		}
		redactors, err := loader.LoadRedactors(doc)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to parse redactor from doc %d", i+1)
		}
		for j := range redactors {
			if merged == nil {
				merged = &redactors[j]
			} else {
				merged.Spec.AppendRules(redactors[j].Spec)
			}
		}
	}
	return merged, nil
}

func validateTroubleshootDocument(doc []byte) error {
	doc, err := docrewrite.ConvertToV1Beta2(doc)
	if err != nil {
		return err
	}
	_, _, err = scheme.Codecs.UniversalDeserializer().Decode(doc, nil, nil)
	return err
}
