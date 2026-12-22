package preflight

import (
	"path"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/multitype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImagePullSecretPreflight(t *testing.T) {
	pass := &v1beta2.SingleOutcome{Message: "Found", URI: "https://example.com/pass"}
	fail := &v1beta2.SingleOutcome{Message: "Missing", URI: "https://example.com/fail"}
	files := map[string][]byte{}
	check := func(registry string, want *v1beta2.SingleOutcome) {
		t.Helper()
		spec := &v1beta2.Analyze{ImagePullSecret: &v1beta2.ImagePullSecret{
			AnalyzeMeta:  v1beta2.AnalyzeMeta{Strict: multitype.FromBool(true)},
			RegistryName: registry,
			Outcomes:     []*v1beta2.Outcome{{Fail: fail}, {Pass: pass}},
		}}
		collected := ClusterCollectResult{
			Context:          t.Context(),
			AllCollectedData: files,
			Spec:             &v1beta2.Preflight{Spec: v1beta2.PreflightSpec{Analyzers: []*v1beta2.Analyze{spec}}},
		}
		results := collected.Analyze()
		require.Len(t, results, 1)
		result := results[0]
		assert.True(t, result.Strict)
		assert.Equal(t, want == pass, result.IsPass)
		assert.Equal(t, want == fail, result.IsFail)
		assert.Equal(t, want.Message, result.Message)
		assert.Equal(t, want.URI, result.URI)
	}

	secretsDir := path.Join(constants.CLUSTER_RESOURCES_DIR, constants.CLUSTER_RESOURCES_IMAGE_PULL_SECRETS)
	check("missing.example", fail)
	files[secretsDir+"-errors.json"] = []byte(`{"missing.example":"forbidden"}`)
	check("missing.example", fail)
	files[path.Join(secretsDir, "app", "pull.json")] = []byte(`{"one.example":"alice","two.example:5000":"bob"}`)
	check("one.example", pass)
	check("two.example:5000", pass)
	check("missing.example", fail)
}
