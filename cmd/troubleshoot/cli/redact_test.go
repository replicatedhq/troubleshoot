package cli

import (
	"os"
	"path/filepath"
	"testing"

	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestRedactFileSymlinkSelectors(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	workspace := t.TempDir()
	dir := filepath.Join(workspace, "bundle")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "logs"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, constants.VERSION_FILENAME), []byte("{}\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "logs", "events.log"), []byte("abc first second third\n"), 0600))
	require.NoError(t, os.Symlink(filepath.Join("logs", "events.log"), filepath.Join(dir, "latest.log")))
	require.NoError(t, os.Symlink("latest.log", filepath.Join(dir, "current.log")))
	bundle, err := collect.CollectorResultFromBundle(dir)
	require.NoError(t, err)
	bundlePath := filepath.Join(workspace, "bundle.tar.gz")
	require.NoError(t, bundle.ArchiveBundle(dir, bundlePath))

	// The last rule matches multiple names but must only remove one character.
	spec := `apiVersion: troubleshoot.sh/v1beta2
kind: Redactor
metadata:
  name: example
spec:
  redactors:
    - fileSelector: {file: latest.log}
      removals: {values: [first]}
    - fileSelector: {files: ["curr*.log"]}
      removals: {values: [second]}
    - fileSelector: {file: logs/events.log}
      removals: {values: [third]}
    - fileSelector: {files: ["*.log", "logs/*.log"]}
      removals:
        regex:
          - redactor: "^."
`
	specPath := filepath.Join(workspace, "redactor.yaml")
	require.NoError(t, os.WriteFile(specPath, []byte(spec), 0600))
	output := filepath.Join(workspace, "redacted.tar.gz")
	cmd := Redact()
	cmd.SetArgs([]string{specPath, "--bundle", bundlePath, "--output", output})
	require.NoError(t, cmd.Execute())

	tmp, root, err := analyzer.DownloadAndExtractSupportBundle(output)
	require.NoError(t, err)
	defer os.RemoveAll(tmp)
	for _, name := range []string{"latest.log", "current.log"} {
		_, err := os.Readlink(filepath.Join(root, name))
		require.NoError(t, err)
		data, err := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, err)
		require.Equal(t, "bc ***HIDDEN*** ***HIDDEN*** ***HIDDEN***\n", string(data))
	}
}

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
