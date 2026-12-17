package supportbundle

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/pkg/errors"
	internalspecs "github.com/replicatedhq/troubleshoot/internal/specs"
	"github.com/replicatedhq/troubleshoot/internal/util"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	"github.com/replicatedhq/troubleshoot/pkg/httputil"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/replicatedhq/troubleshoot/pkg/oci"
	"github.com/replicatedhq/troubleshoot/pkg/specs"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// loadFromSecret is a package-level hook so tests can stub out cluster access.
var loadFromSecret = specs.LoadFromSecret

// GetSupportBundleFromURI downloads and parses a support bundle from a URI and returns a SupportBundle object
func GetSupportBundleFromURI(bundleURI string) (*troubleshootv1beta2.SupportBundle, error) {
	bundle, _, err := loadBundleDocuments(bundleURI)
	if err != nil {
		return nil, err
	}
	bundle, _ = resolveBundleURI(bundle)
	return bundle, nil
}

// --dry-run prints the Redactor before the SupportBundle. Find the bundle
// independently of document order and keep the other documents for collection.
func loadBundleDocuments(uri string) (*troubleshootv1beta2.SupportBundle, []string, error) {
	content, err := LoadSupportBundleSpec(uri)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to load collector spec")
	}
	docs := util.SplitYAML(string(content))
	for i, doc := range docs {
		var meta metav1.TypeMeta
		if yaml.Unmarshal([]byte(doc), &meta) == nil && (meta.Kind == "SupportBundle" || meta.Kind == "Collector") {
			bundle, err := ParseSupportBundle([]byte(doc), false)
			if err != nil {
				return nil, nil, errors.Wrap(err, "failed to parse collector")
			}
			return bundle, append(docs[:i], docs[i+1:]...), nil
		}
	}
	return nil, nil, errors.New("failed to parse collector: missing SupportBundle or Collector")
}

// Follow one reference, retaining the local fallback if it is unavailable.
func resolveBundleURI(bundle *troubleshootv1beta2.SupportBundle) (*troubleshootv1beta2.SupportBundle, []string) {
	if bundle.Spec.Uri != "" {
		upstream, docs, err := loadBundleDocuments(bundle.Spec.Uri)
		if err == nil {
			return upstream, docs
		}
		klog.Errorf("failed to load upstream supportbundle, falling back")
	}
	return bundle, nil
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
	return loadBundleRedactors("", nil, []string{redactorURI}, nil)
}

// GetRedactorsFromURIs returns only custom rules. Use GetRedactorSpecFromURIs
// to preserve built-in redactor configuration as well.
func GetRedactorsFromURIs(redactorURIs []string) ([]*troubleshootv1beta2.Redact, error) {
	spec, err := GetRedactorSpecFromURIs(redactorURIs)
	if err != nil {
		return nil, err
	}
	if spec.Redactors == nil {
		return []*troubleshootv1beta2.Redact{}, nil
	}
	return spec.Redactors, nil
}

// GetRedactorSpecFromURIs combines redaction rules in URI order.
func GetRedactorSpecFromURIs(redactorURIs []string) (troubleshootv1beta2.RedactorSpec, error) {
	r, err := loadBundleRedactors("", nil, redactorURIs, nil)
	if r == nil {
		return troubleshootv1beta2.RedactorSpec{}, err
	}
	return r.Spec, nil
}

func isHTTPSource(uri string) bool {
	u, err := url.Parse(uri)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https")
}

// Keep explicit SDK inputs in caller order. As in the CLI, a downloaded
// bundle's embedded rules go after the last local input.
func loadBundleRedactors(bundleURI string, docs, uris, upstream []string) (*troubleshootv1beta2.Redactor, error) {
	embedded, err := loader.LoadRedactors(docs...)
	if err != nil {
		return nil, err
	}
	var sources []*loader.TroubleshootKinds
	remoteBundle := isHTTPSource(bundleURI)
	position := 0
	for i, uri := range uris {
		// A Secret's bundle and redactor come from different keys.
		if uri == bundleURI && !strings.HasPrefix(uri, "secret/") && len(embedded.RedactorsV1Beta2) > 0 {
			sources = append(sources, embedded)
			continue
		}
		source, err := loadRedactorInput(uri, i+1)
		if err != nil {
			return nil, err
		}
		sources = append(sources, source)
		if remoteBundle && !isHTTPSource(uri) {
			position = i + 1
		}
	}
	if !slices.Contains(sources, embedded) {
		sources = slices.Insert(sources, position, embedded)
	}
	kinds := loader.NewTroubleshootKinds()
	for _, source := range sources {
		kinds.Add(source)
	}
	if len(upstream) > 0 {
		referenced, err := loader.LoadRedactors(upstream...)
		if err != nil {
			return nil, errors.Wrap(err, "failed to parse upstream redactors")
		}
		kinds.AddUpstreamRedactors(referenced)
	}
	return kinds.MergedRedactor()
}

func loadRedactorInput(uri string, index int) (*loader.TroubleshootKinds, error) {
	label := uri
	remote := strings.Contains(uri, "://") || strings.HasPrefix(uri, "//")
	if remote {
		u, err := url.Parse(uri)
		if err != nil || u.Host == "" {
			return nil, errors.Errorf("invalid Redactor input %d URL", index)
		}
		label = u.Host
	}
	name := fmt.Sprintf("Redactor input %d (%s)", index, label)
	raw, err := LoadRedactorSpec(uri)
	if err != nil {
		if remote {
			return nil, errors.Wrapf(internalspecs.RedactorDownloadError(label, err), "input %d", index)
		}
		return nil, errors.Wrapf(err, "failed to load %s", name)
	}
	source, err := loader.LoadRedactors(string(raw))
	if err != nil {
		return nil, errors.Wrap(err, name)
	}
	return source, source.RequireRedactor(name)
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

		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, internalspecs.HTTPStatusError(resp.StatusCode))
		}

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
	r, err := loadBundleRedactors("", docs, nil, nil)
	if r == nil {
		return nil, err
	}
	return r.Spec.Redactors, nil
}
