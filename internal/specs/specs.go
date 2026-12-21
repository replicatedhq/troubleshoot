package specs

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/fatih/color"
	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/internal/util"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/k8sutil"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/replicatedhq/troubleshoot/pkg/oci"
	"github.com/replicatedhq/troubleshoot/pkg/types"
	"github.com/spf13/viper"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

// SplitTroubleshootSecretLabelSelector splits a label selector into two selectors, if applicable:
// 1. troubleshoot.io/kind=support-bundle and non-troubleshoot (if contains) labels selector.
// 2. troubleshoot.sh/kind=support-bundle and non-troubleshoot (if contains) labels selector.
func SplitTroubleshootSecretLabelSelector(ctx context.Context, labelSelector labels.Selector) ([]string, error) {

	klog.V(1).Infof("Split %q selector into troubleshoot and non-troubleshoot labels selector separately, if applicable", labelSelector.String())

	selectorRequirements, selectorSelectable := labelSelector.Requirements()
	if !selectorSelectable {
		return nil, errors.Errorf("Selector %q is not selectable", labelSelector.String())
	}

	var troubleshootReqs, otherReqs []labels.Requirement

	for _, req := range selectorRequirements {
		if req.Key() == constants.TroubleshootIOLabelKey || req.Key() == constants.TroubleshootSHLabelKey {
			troubleshootReqs = append(troubleshootReqs, req)
		} else {
			otherReqs = append(otherReqs, req)
		}
	}

	parsedSelectorStrings := make([]string, 0)
	// Combine each troubleshoot requirement with other requirements to form new selectors
	s := labelSelector.String()
	if len(troubleshootReqs) == 0 && s != "" {
		return []string{s}, nil
	}

	for _, tReq := range troubleshootReqs {
		reqs := append(otherReqs, tReq)
		newSelector := labels.NewSelector().Add(reqs...)
		parsedSelectorStrings = append(parsedSelectorStrings, newSelector.String())
	}

	return parsedSelectorStrings, nil
}

var httpClient = &http.Client{
	Timeout: 30 * time.Second,
}

// LoadFromCLIArgs loads troubleshoot specs from args passed to a CLI command.
// This loader function is meant for troubleshoot CLI commands only, hence not making it public.
// It will contain opinionated logic for CLI commands such as interpreting viper flags,
// supporting secret/ uri format, downloading from OCI registry and other URLs, etc.
func LoadFromCLIArgs(ctx context.Context, client kubernetes.Interface, args []string, vp *viper.Viper) (*loader.TroubleshootKinds, error) {
	return loadFromCLIArgs(ctx, client, args, vp, false)
}

func LoadPreflightsFromCLIArgs(ctx context.Context, client kubernetes.Interface, args []string, vp *viper.Viper) (*loader.TroubleshootKinds, error) {
	return loadFromCLIArgs(ctx, client, args, vp, true)
}

func loadFromCLIArgs(ctx context.Context, client kubernetes.Interface, args []string, vp *viper.Viper, preflightsOnly bool) (*loader.TroubleshootKinds, error) {
	// Let's always ensure we have a context
	if ctx == nil {
		ctx = context.Background()
	}

	kinds := loader.NewTroubleshootKinds()
	downloads := loader.NewTroubleshootKinds()
	loadOptions := loader.LoadOptions{
		Client:          client,
		Namespace:       vp.GetString("namespace"),
		PreflightsOnly:  preflightsOnly,
		StrictRedactors: !preflightsOnly,
	}

	sources := slices.Clone(args)
	var redactors []string
	if !preflightsOnly {
		redactors = vp.GetStringSlice("redactors")
		for _, uri := range redactors {
			if !slices.Contains(sources, uri) {
				sources = append(sources, uri)
			}
		}
	}
	for i, v := range sources {
		redactorIndex := slices.Index(redactors, v)
		requestedRedactor := redactorIndex >= 0
		var downloadHost string
		var rawSpecs []string
		if strings.HasPrefix(v, "secret/") {
			// format secret/namespace-name/secret-name[/data-key]
			pathParts := strings.Split(v, "/")
			if len(pathParts) > 4 {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("secret path %s must have at most 4 components", v))
			}
			if len(pathParts) < 3 {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("secret path %s must have at least 3 components", v))
			}

			data, err := LoadFromSecret(ctx, client, pathParts[1], pathParts[2])
			if err != nil {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Wrap(err, "failed to get spec from secret"))
			}

			// If we have a key defined, then load specs from that key only.
			if len(pathParts) == 4 {
				spec, ok := data[pathParts[3]]
				if ok {
					rawSpecs = append(rawSpecs, string(spec))
				}
			} else {
				// Append all data in the secret. Some may not be specs, but that's ok. They will be ignored.
				for _, spec := range data {
					rawSpecs = append(rawSpecs, string(spec))
				}
			}
		} else if strings.HasPrefix(v, "configmap/") {
			// format configmap/namespace-name/configmap-name[/data-key]
			pathParts := strings.Split(v, "/")
			if len(pathParts) > 4 {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("configmap path %s must have at most 4 components", v))
			}
			if len(pathParts) < 3 {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("configmap path %s must have at least 3 components", v))
			}

			data, err := LoadFromConfigMap(ctx, client, pathParts[1], pathParts[2])
			if err != nil {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Wrap(err, "failed to get spec from configmap"))
			}

			// If we have a key defined, then load specs from that key only.
			if len(pathParts) == 4 {
				spec, ok := data[pathParts[3]]
				if ok {
					rawSpecs = append(rawSpecs, spec)
				}
			} else {
				// Append all data in the configmap. Some may not be specs, but that's ok. They will be ignored.
				for _, spec := range data {
					rawSpecs = append(rawSpecs, spec)
				}
			}
		} else if _, err := os.Stat(v); err == nil {
			b, err := os.ReadFile(v)
			if err != nil {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
			}

			rawSpecs = append(rawSpecs, string(b))
		} else if v == "-" {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_CATCH_ALL, err)
			}
			rawSpecs = append(rawSpecs, string(b))
		} else {
			u, err := url.Parse(v)
			if err != nil {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
			}

			if u.Scheme == "oci" {
				content, err := oci.PullSpecsFromOCI(ctx, v)
				if err != nil {
					if err == oci.ErrNoRelease {
						return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, errors.Errorf("no release found for %s.\nCheck the oci:// uri for errors or contact the application vendor for support.", v))
					}

					return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
				}

				rawSpecs = append(rawSpecs, content...)
			} else {
				if !util.IsURL(v) {
					return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, fmt.Errorf("%s is not a URL and was not found", v))
				}
				headers := map[string]string{}

				if u.Host == "kots.io" {
					headers["User-Agent"] = "Replicated_Troubleshoot/v1beta1"
				}
				rawURLSpec, err := downloadFromHttpURL(ctx, v, headers)
				if err != nil {
					if requestedRedactor {
						return nil, RedactorDownloadError(u.Host, err)
					}
					fmt.Println(color.YellowString("failed to download spec from URI %q: %s\n", u.Host, downloadErrorReason(err)))
					continue
				}
				rawSpecs = append(rawSpecs, rawURLSpec)
				downloadHost = u.Host
			}
		}
		if preflightsOnly {
			// Preflights use one batch to preserve their order and partial errors.
			loadOptions.RawSpecs = append(loadOptions.RawSpecs, rawSpecs...)
			continue
		}
		// Parse a shared input only once. A redactor-only source must
		// never contribute collectors or resolve unrelated references.
		var source *loader.TroubleshootKinds
		var err error
		if i >= len(args) {
			source, err = loader.LoadRedactors(rawSpecs...)
		} else {
			loadOptions.RawSpecs = rawSpecs
			source, err = loader.LoadSpecs(ctx, loadOptions)
		}
		if err != nil {
			if requestedRedactor {
				return nil, errors.Wrapf(err, "--redactors input %d", redactorIndex+1)
			}
			if downloadHost == "" || errors.Is(err, loader.ErrInvalidRedactor) {
				return nil, err
			}
			fmt.Println(color.YellowString("failed to load spec from URI %q: %v\n", downloadHost, err))
			continue
		}
		if requestedRedactor {
			if err := source.RequireRedactor(fmt.Sprintf("--redactors input %d", redactorIndex+1)); err != nil {
				return nil, err
			}
		}
		if downloadHost != "" {
			// Never follow a second URI from a downloaded bundle.
			for i := range source.SupportBundlesV1Beta2 {
				source.SupportBundlesV1Beta2[i].Spec.Uri = ""
			}
			downloads.Add(source)
		} else {
			kinds.Add(source)
		}
	}

	if preflightsOnly {
		return loader.LoadSpecs(ctx, loadOptions)
	}
	// Local specs (including --redactors) have always run before HTTP specs.
	kinds.Add(downloads)

	if vp.GetBool("load-cluster-specs") {
		clusterKinds, err := LoadFromCluster(ctx, client, vp.GetStringSlice("selector"), vp.GetString("namespace"))
		if err != nil {
			if kinds.IsEmpty() || errors.Is(err, loader.ErrInvalidRedactor) {
				return nil, types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
			}
			fmt.Println(color.YellowString("failed to load specs from cluster: %v\n", err))
		} else {
			kinds.Add(clusterKinds)
		}
	}

	return kinds, nil
}

// HTTPStatusError keeps only the numeric status, never the server's response body.
type HTTPStatusError int

func (status HTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", status)
}

// RedactorDownloadError preserves the cause for callers. The message shows
// HTTP status, cancellation, or deadline expiry. Other failures display
// "request failed" because raw errors can contain signed redirect URLs.
func RedactorDownloadError(host string, err error) error {
	code := constants.EXIT_CODE_CATCH_ALL
	var exitErr *types.ExitCodeError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitStatus()
	}
	return &types.ExitCodeError{
		Code: code,
		Msg:  fmt.Sprintf("failed to download Redactor input from %s: %s", host, downloadErrorReason(err)),
		Err:  err,
	}
}

func downloadErrorReason(err error) string {
	var status HTTPStatusError
	switch {
	case errors.As(err, &status):
		return status.Error()
	case errors.Is(err, context.Canceled):
		return context.Canceled.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded.Error()
	default:
		return "request failed"
	}
}

func downloadFromHttpURL(ctx context.Context, url string, headers map[string]string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		// exit code: should this be catch all or spec issues...?
		return "", types.NewExitCodeError(constants.EXIT_CODE_CATCH_ALL, err)
	}
	klog.V(1).Infof("Downloading troubleshoot specs from %s", req.URL.Host)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		// exit code: should this be catch all or spec issues...?
		return "", types.NewExitCodeError(constants.EXIT_CODE_CATCH_ALL, err)
	}
	defer resp.Body.Close()

	klog.V(1).Infof("Response status: %d", resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return "", types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, HTTPStatusError(resp.StatusCode))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", types.NewExitCodeError(constants.EXIT_CODE_SPEC_ISSUES, err)
	}
	return string(body), nil
}

// Keep the Kubernetes resource and data key with the YAML until we know
// which discovered Redactors supply exclusions. A key can hold multiple specs.
type clusterSpec struct {
	source string
	raw    string
}

type clusterSpecs []clusterSpec

func (specs clusterSpecs) documents() []string {
	var docs []string
	for _, spec := range specs {
		docs = append(docs, spec.raw)
	}
	return docs
}

// LoadFromCluster loads troubleshoot specs from the cluster based on the provided labels.
// By default this will be troubleshoot.io/kind=support-bundle and troubleshoot.sh/kind=support-bundle
// labels. We search for secrets and configmaps with the label selector and extract the raw data.
// We then load the specs from the raw data. If the user does not have sufficient permissions
// to list & read secrets and configmaps from all namespaces, we will fallback to trying each
// namespace individually, and eventually default to the configured kubeconfig namespace.
func LoadFromCluster(ctx context.Context, client kubernetes.Interface, selectors []string, ns string) (*loader.TroubleshootKinds, error) {
	klog.V(1).Infof("Load troubleshoot specs from the cluster using selectors: %v", selectors)

	if reflect.DeepEqual(selectors, []string{"troubleshoot.sh/kind=support-bundle"}) {
		// Its the default selector so we append troubleshoot.io/kind=support-bundle to it due to backwards compatibility
		selectors = append(selectors, "troubleshoot.io/kind=support-bundle")
	}

	labelSelector := strings.Join(selectors, ",")

	parsedSelector, err := labels.Parse(labelSelector)
	if err != nil {
		return nil, errors.Wrap(err, "unable to parse selector")
	}

	// List of namespaces we want to search for secrets and configmaps with support bundle specs
	namespaces := []string{}
	if ns != "" {
		// Just progress with the namespace provided
		namespaces = []string{ns}
	} else {
		// Check if I can read secrets and configmaps in all namespaces
		ican, err := k8sutil.CanIListAndGetAllSecretsAndConfigMaps(ctx, client)
		if err != nil {
			return nil, errors.Wrap(err, "failed to check if I can read secrets and configmaps")
		}
		klog.V(1).Infof("Can I read any secrets and configmaps: %v", ican)

		if ican {
			// I can read secrets and configmaps in all namespaces
			// No need to iterate over all namespaces
			namespaces = []string{""}
		} else {
			// Get list of all namespaces and try to find specs from each namespace
			nsList, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			if err != nil {
				if k8serrors.IsForbidden(err) {
					kubeconfig := k8sutil.GetKubeconfig()
					ns, _, err := kubeconfig.Namespace()
					if err != nil {
						return nil, errors.Wrap(err, "failed to get namespace from kubeconfig")
					}
					// If we are not allowed to list namespaces, just use the default namespace
					// configured in the kubeconfig
					namespaces = []string{ns}
				} else {
					return nil, errors.Wrap(err, "failed to list namespaces")
				}
			}

			for _, ns := range nsList.Items {
				namespaces = append(namespaces, ns.Name)
			}
		}
	}

	var discovered clusterSpecs

	parsedSelectorStrings, err := SplitTroubleshootSecretLabelSelector(ctx, parsedSelector)
	if err != nil {
		klog.Errorf("failed to parse troubleshoot labels selector %s", err)
	}

	// Iteratively search for troubleshoot specs in all namespaces using the given selectors
	for _, parsedSelectorString := range parsedSelectorStrings {
		klog.V(1).Infof("Search specs from [%q] namespace using %q selector", strings.Join(namespaces, ", "), parsedSelectorString)
		for _, ns := range namespaces {
			for _, key := range []string{constants.SupportBundleKey, constants.PreflightKey, constants.RedactorKey} {
				specs, err := discoverSecrets(ctx, client, parsedSelectorString, ns, key)
				if err != nil {
					if !k8serrors.IsForbidden(err) {
						klog.Errorf("failed to load support bundle spec from secrets: %s", err)
					} else {
						klog.Warningf("Reading secrets from %q namespace forbidden", ns)
					}
				}
				discovered = append(discovered, specs...)

				specs, err = discoverConfigMaps(ctx, client, parsedSelectorString, ns, key)
				if err != nil {
					if !k8serrors.IsForbidden(err) {
						klog.Errorf("failed to load support bundle spec from configmap: %s", err)
					} else {
						klog.Warningf("Reading configmaps from %q namespace forbidden", ns)
					}
				}
				discovered = append(discovered, specs...)
			}
		}
	}

	return discovered.load(ctx, client, ns, os.Stderr)
}

func (specs clusterSpecs) load(ctx context.Context, client kubernetes.Interface, ns string, warnings io.Writer) (*loader.TroubleshootKinds, error) {
	kinds, err := loader.LoadSpecs(ctx, loader.LoadOptions{
		RawSpecs:  specs.documents(),
		Client:    client,
		Namespace: ns,
	})
	if err != nil {
		return nil, err
	}

	// Discovery is best effort. When built-ins are excluded, decode the original
	// Redactors strictly so a malformed custom rule cannot silently disappear.
	if !slices.ContainsFunc(kinds.RedactorsV1Beta2, hasExclusions) {
		return kinds, nil
	}
	kinds.RedactorsV1Beta2 = nil
	for _, spec := range specs {
		rules, err := loader.LoadRedactors(spec.raw)
		if err != nil {
			return nil, errors.Wrap(err, spec.source)
		}
		for i, rule := range rules.RedactorsV1Beta2 {
			if !hasExclusions(rule) {
				continue
			}
			name := fmt.Sprintf("#%d", i+1)
			if rule.Name != "" {
				name = fmt.Sprintf("%q", rule.Name)
			}
			// Use the collection progress prefix for Embedded Cluster and stderr
			// so the warning is visible without verbose logging or changing dry-run YAML.
			fmt.Fprintf(warnings, "Collecting support bundle: Warning: discovered Redactor %s in %s sets builtinRedactors.excludeFiles. Matching files skip built-in redaction.\n", name, spec.source)
		}
		kinds.Add(rules)
	}
	return kinds, nil
}

func hasExclusions(rule troubleshootv1beta2.Redactor) bool {
	b := rule.Spec.BuiltinRedactors
	return b != nil && len(b.ExcludeFiles) > 0
}

// LoadAdditionalSpecFromURIs loads additional specs from the URIs provided in the kinds.
// This function will modify kinds in place.
func LoadAdditionalSpecFromURIs(ctx context.Context, kinds *loader.TroubleshootKinds) {
	loadAdditionalSpecFromURIs(ctx, kinds, false)
}

// LoadAdditionalPreflightSpecFromURIs keeps local checks when the remote spec cannot be decoded.
func LoadAdditionalPreflightSpecFromURIs(ctx context.Context, kinds *loader.TroubleshootKinds) {
	loadAdditionalSpecFromURIs(ctx, kinds, true)
}

func loadAdditionalSpecFromURIs(ctx context.Context, kinds *loader.TroubleshootKinds, preflightsOnly bool) {
	obj := reflect.ValueOf(*kinds)
	for i := 0; i < obj.NumField(); i++ {
		field := obj.Field(i)
		if field.Kind() != reflect.Slice {
			continue
		}

		for j := 0; j < field.Len(); j++ {
			current := field.Index(j)
			uri, hasFallback := specURIAndFallback(current)
			if uri == "" {
				continue
			}
			rawSpec, err := downloadFromHttpURL(ctx, uri, nil)
			if err != nil {
				klog.Warningf("failed to download spec from URI %q: %v", uri, err)
				continue
			}

			uriKinds, err := loader.LoadSpecs(ctx, loader.LoadOptions{
				RawSpec:        rawSpec,
				PreflightsOnly: preflightsOnly,
			})
			if err != nil {
				if preflightsOnly {
					kinds.SkippedPreflights = stderrors.Join(kinds.SkippedPreflights, err)
				} else {
					klog.Warningf("failed to load spec from URI %q: %v", uri, err)
				}
				continue
			}

			if uriKinds.SkippedPreflights != nil {
				kinds.SkippedPreflights = stderrors.Join(kinds.SkippedPreflights, uriKinds.SkippedPreflights)
			}
			// Replace the stub in place, even when the API version changes.
			replacement := getFirstSpecOf(uriKinds, current.Type())
			if !replacement.IsValid() {
				klog.Warningf("failed to read spec of type %s in URI %s", current.Type().Name(), uri)
				continue
			}
			// If the stub has no checks of its own, keep the usable checks
			// in the remote document and report its broken URI normally.
			if doc, ok := replacement.Interface().(loader.PreflightDocument); ok && doc.InvalidURI != nil && hasFallback {
				kinds.SkippedPreflights = stderrors.Join(kinds.SkippedPreflights, doc.InvalidURI)
				continue
			}
			current.Set(replacement)
		}
	}
}

func specURIAndFallback(current reflect.Value) (string, bool) {
	if doc, ok := current.Interface().(loader.PreflightDocument); ok {
		if doc.V1Beta3 != nil {
			return doc.V1Beta3.Spec.Uri, len(doc.V1Beta3.Spec.Analyzers) > 0
		}
		if doc.V1Beta2 != nil {
			return doc.V1Beta2.Spec.Uri, len(doc.V1Beta2.Spec.Analyzers) > 0
		}
		return "", false
	}
	spec := current.FieldByName("Spec")
	if spec.IsValid() {
		if uri := spec.FieldByName("Uri"); uri.Kind() == reflect.String {
			return uri.String(), false
		}
	}
	return "", false
}

// dynamically get spec from kinds of the given type
// return first element of the spec slice
func getFirstSpecOf(kinds *loader.TroubleshootKinds, specType reflect.Type) reflect.Value {
	obj := reflect.ValueOf(*kinds)
	for i := 0; i < obj.NumField(); i++ {
		field := obj.Field(i)
		if field.Kind() != reflect.Slice {
			continue
		}
		if field.Len() > 0 {
			if field.Index(0).Type() == specType {
				// return first element
				return field.Index(0)
			}
		}
	}
	return reflect.Value{}
}
