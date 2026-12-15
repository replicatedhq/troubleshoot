package analyzer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImagePullSecretLocalBundle(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, constants.VERSION_FILENAME), nil, 0600))
	write := func(path, contents string) {
		t.Helper()
		file := filepath.Join(root, "cluster-resources", path)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, []byte(contents), 0600))
	}
	check := func(registry string, wantPass bool) {
		t.Helper()
		spec := &v1beta2.Analyze{ImagePullSecret: &v1beta2.ImagePullSecret{
			RegistryName: registry,
			Outcomes: []*v1beta2.Outcome{
				nil, // A conditional template can leave an empty outcome.
				{Fail: &v1beta2.SingleOutcome{Message: "Missing", URI: "https://example.com/help"}},
			},
		}}
		results, err := AnalyzeLocal(t.Context(), root, []*v1beta2.Analyze{spec}, nil)
		require.NoError(t, err)
		require.Len(t, results, 1)
		result := results[0]
		assert.Equal(t, wantPass, result.IsPass)
		assert.Equal(t, !wantPass, result.IsFail)
		if wantPass {
			assert.Equal(t, "Credentials to pull from: "+registry+" found", result.Message)
			assert.Empty(t, result.URI)
		} else {
			assert.Equal(t, "Missing", result.Message)
			assert.Equal(t, "https://example.com/help", result.URI)
		}
	}

	check("missing.example", false)
	write("image-pull-secrets-errors.json", `{"missing.example":"forbidden"}`)
	check("missing.example", false)
	write("image-pull-secrets/app/pull.json", `{"one.example":"alice","two.example:5000":"bob"}`)
	write("image-pull-secrets/other/pull.json", `{"legacy.example":"carol"}`)
	check("one.example", true)
	check("two.example:5000", true)
	check("legacy.example", true)
	check("missing.example", false)
}

func TestImagePullSecretErrors(t *testing.T) {
	spec := &v1beta2.Analyze{ImagePullSecret: &v1beta2.ImagePullSecret{RegistryName: "one.example"}}
	readErr := errors.New("cannot read secret")
	_, err := Analyze(t.Context(), spec, nil, func(string, []string) (map[string][]byte, error) {
		return nil, readErr
	})
	require.ErrorIs(t, err, readErr)

	_, err = Analyze(t.Context(), spec, nil, func(string, []string) (map[string][]byte, error) {
		return map[string][]byte{"broken.json": []byte("{")}, nil
	})
	require.ErrorContains(t, err, "failed to parse registry secret")
}
