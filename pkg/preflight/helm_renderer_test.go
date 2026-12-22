package preflight

import (
	"testing"

	"helm.sh/helm/v4/pkg/chart/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHelmRenderCapabilities_PinKubeVersionToHelmV3Default verifies that the
// capabilities used to render templates pin KubeVersion to helm v3's hardcoded
// default (v1.20.0) instead of passing helm v4's common.DefaultCapabilities
// through. helm v4 derives DefaultCapabilities.KubeVersion from the linked
// k8s.io/client-go module (v1.37.0 at the version this repo links), which would
// silently change how templates branching on .Capabilities.KubeVersion render.
//
// In a go test binary helm v4's DefaultCapabilities also reports v1.20.0
// (its testing.Testing() fallback), so a pass-through would be masked here.
// The test therefore swaps the package default for a distinguishable sentinel
// first; with the pin in place the sentinel must not leak into rendered output.
//
// This test must not call t.Parallel(): it temporarily mutates helm's
// package-level DefaultCapabilities. Sequential top-level tests never overlap
// parallel ones in the same package, so the swap is isolated.
func TestHelmRenderCapabilities_PinKubeVersionToHelmV3Default(t *testing.T) {
	sentinelVersion := "v9.99.0"
	sentinel, err := common.ParseKubeVersion(sentinelVersion)
	require.NoError(t, err)

	original := common.DefaultCapabilities
	swapped := original.Copy()
	swapped.KubeVersion = *sentinel
	common.DefaultCapabilities = swapped
	t.Cleanup(func() { common.DefaultCapabilities = original })

	require.Equal(t, sentinelVersion, common.DefaultCapabilities.KubeVersion.Version,
		"sentinel swap must be in effect for this test to be meaningful")

	caps, err := helmRenderCapabilities()
	require.NoError(t, err)

	// KubeVersion must be helm v3's hardcoded default, not the sentinel.
	assert.Equal(t, "v1.20.0", caps.KubeVersion.Version)
	assert.Equal(t, "v1.20.0", caps.KubeVersion.String())
	assert.Equal(t, "v1.20.0", caps.KubeVersion.GitVersion())
	assert.Equal(t, "1", caps.KubeVersion.Major)
	assert.Equal(t, "20", caps.KubeVersion.Minor)

	// The v4 defaults for APIVersions are kept: they are derived from the same
	// client-go scheme the pre-upgrade binary linked, so they carry no drift.
	assert.True(t, caps.APIVersions.Has("apps/v1"))

	// End to end: a template branching on .Capabilities must render against
	// v1.20.0 regardless of the ambient default capabilities.
	const tmpl = `kubeVersion: {{ .Capabilities.KubeVersion.GitVersion }}
majorMinor: {{ .Capabilities.KubeVersion.Major }}.{{ .Capabilities.KubeVersion.Minor }}
atLeast121: {{ semverCompare ">=1.21-0" .Capabilities.KubeVersion.GitVersion }}
hasAppsV1: {{ .Capabilities.APIVersions.Has "apps/v1" }}
`
	rendered, err := RenderWithHelmTemplate(tmpl, map[string]interface{}{})
	require.NoError(t, err)

	assert.Contains(t, rendered, "kubeVersion: v1.20.0")
	assert.Contains(t, rendered, "majorMinor: 1.20")
	assert.Contains(t, rendered, "atLeast121: false",
		"v1.20.0 must fail a >=1.21 semver gate; true means the sentinel leaked")
	assert.Contains(t, rendered, "hasAppsV1: true")
	assert.NotContains(t, rendered, sentinelVersion)
}
