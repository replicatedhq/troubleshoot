package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestRedactRejectsDirectorySymlinkWithFileSelector(t *testing.T) {
	workspace := t.TempDir()
	bundleDir := filepath.Join(workspace, "bundle")
	logsDir := filepath.Join(bundleDir, "logs")
	require.NoError(t, os.MkdirAll(logsDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(bundleDir, constants.VERSION_FILENAME), []byte("{}\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(logsDir, "events.log"), []byte("example event\n"), 0600))
	require.NoError(t, os.Symlink(logsDir, filepath.Join(bundleDir, "current")))

	bundle, err := collect.CollectorResultFromBundle(bundleDir)
	require.NoError(t, err)
	bundlePath := filepath.Join(workspace, "bundle.tar.gz")
	require.NoError(t, bundle.ArchiveBundle(bundleDir, bundlePath))

	for _, selector := range []string{"file: current/events.log", "files: [current/*.log]"} {
		t.Run(selector, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			spec := `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
metadata:
  name: example
spec:
  redactors:
    - name: example
      fileSelector:
        ` + selector + `
      removals:
        values: [example]
`
			specPath := filepath.Join(t.TempDir(), "redactor.yaml")
			require.NoError(t, os.WriteFile(specPath, []byte(spec), 0600))
			outputPath := filepath.Join(t.TempDir(), "redacted.tar.gz")

			cmd := Redact()
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{specPath, "--bundle", bundlePath, "--output", outputPath})
			err := cmd.Execute()
			require.ErrorContains(t, err, `directory symlink "current"`)
			require.NoFileExists(t, outputPath)
		})
	}
}
