package preflight

import (
	"fmt"
	"sort"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/engine"
)

// keepHelmImports ensures Helm modules are retained by the linker until we wire them in.
var _ any = func() any {
	_ = engine.Engine{}
	_ = chart.Chart{}
	_ = common.Values{}
	return nil
}()

// helmV3DefaultKubeVersion is the Kubernetes version hardcoded by helm v3's
// chartutil.DefaultCapabilities, which preflight has always rendered v1beta3
// templates against. helm v4's common.DefaultCapabilities instead derives
// KubeVersion from the linked k8s.io/client-go module, which would silently
// change how templates that branch on .Capabilities.KubeVersion render.
// Preflight renders specs offline, with no cluster to query, so pin the helm
// v3 default to keep rendered output stable across the helm v4 upgrade.
const helmV3DefaultKubeVersion = "v1.20.0"

// helmRenderCapabilities returns the Capabilities preflight renders v1beta3
// templates with: helm v4's defaults for APIVersions and HelmVersion, but
// KubeVersion pinned to helm v3's hardcoded default, so templates branching
// on .Capabilities.KubeVersion render the same as before the helm v4 upgrade.
func helmRenderCapabilities() (*common.Capabilities, error) {
	caps := common.DefaultCapabilities.Copy()
	kubeVersion, err := common.ParseKubeVersion(helmV3DefaultKubeVersion)
	if err != nil {
		return nil, fmt.Errorf("parse default kube version %q: %w", helmV3DefaultKubeVersion, err)
	}
	caps.KubeVersion = *kubeVersion
	return caps, nil
}

// RenderWithHelmTemplate renders a single YAML template string using Helm's engine
// with the provided values (corresponding to .Values in Helm templates).
// Rendering uses helm v3's default KubeVersion (v1.20.0); see
// helmV3DefaultKubeVersion for why.
func RenderWithHelmTemplate(templateContent string, values map[string]interface{}) (string, error) {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{
			Name:       "preflight-templating",
			APIVersion: chart.APIVersionV2,
			Type:       "application",
		},
		Templates: []*common.File{
			{
				Name: "templates/preflight.yaml",
				Data: []byte(templateContent),
			},
		},
	}

	releaseOpts := common.ReleaseOptions{
		Name:      "preflight",
		Namespace: "default",
		IsInstall: true,
		IsUpgrade: false,
		Revision:  1,
	}
	caps, err := helmRenderCapabilities()
	if err != nil {
		return "", err
	}

	renderVals, err := util.ToRenderValues(ch, common.Values(values), releaseOpts, caps)
	if err != nil {
		return "", fmt.Errorf("build render values: %w", err)
	}

	eng := engine.Engine{}
	out, err := eng.Render(ch, renderVals)
	if err != nil {
		return "", fmt.Errorf("helm render: %w", err)
	}
	if len(out) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return out[keys[0]], nil
}
