package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/redact"
	"github.com/replicatedhq/troubleshoot/pkg/supportbundle"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestBundleRedactionEntryPoints(t *testing.T) {
	t.Cleanup(redact.ResetRedactionList)
	t.Cleanup(viper.Reset)
	log := filepath.Join(t.TempDir(), "app.log")
	require.NoError(t, os.WriteFile(log, []byte("password=original; customer_id=abc123\n"), 0600))
	bundle := fmt.Sprintf("apiVersion: troubleshoot.sh/v1beta2\nkind: SupportBundle\nspec:\n  hostCollectors:\n  - copy: {path: %q}\n", log)
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n"
	const maskID = header + "  redactors: [{removals: {regex: [{redactor: '(customer_id=)(?P<mask>[a-z0-9]+)'}]}}]\n"
	const exclude = header + "  builtinRedactors: {excludeFiles: ['host-collectors/copy/*.log']}\n"
	// Masking the key before the value prevents the ID regex from matching.
	const maskKey = header + "  redactors: [{removals: {values: [customer_id]}}]\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/mask-id" {
			fmt.Fprint(w, maskID)
			return
		}
		fmt.Fprint(w, bundle+"---\n"+maskKey)
		if req.URL.Path != "/positional" {
			fmt.Fprint(w, "---\n"+exclude)
		}
	}))
	defer srv.Close()
	options := func(enabled bool) supportbundle.SupportBundleCreateOpts {
		return supportbundle.SupportBundleCreateOpts{
			KubernetesRestConfig: &rest.Config{}, ProgressChan: make(chan interface{}, 10),
			Redact: enabled, OutputPath: filepath.Join(t.TempDir(), "bundle.tar.gz"),
		}
	}
	check := func(t *testing.T, path, want string) {
		t.Helper()
		tmp, root, err := analyzer.DownloadAndExtractSupportBundle(path)
		require.NoError(t, err)
		defer os.RemoveAll(tmp)
		data, err := os.ReadFile(filepath.Join(root, "host-collectors/copy/app.log"))
		require.NoError(t, err)
		require.Equal(t, want+"\n", string(data))
	}
	t.Run("embedded exclusions preserve explicit SDK order", func(t *testing.T) {
		spec := testutils.ServeFromFilePath(t, bundle+"---\n"+exclude)
		rules := []string{srv.URL + "/mask-id", testutils.ServeFromFilePath(t, maskKey)}
		sdk, err := supportbundle.CollectSupportBundleFromURI(spec, rules, options(true))
		require.NoError(t, err)
		check(t, sdk.ArchivePath, "password=original; ***HIDDEN***=***HIDDEN***")
	})
	wrapped := fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\ndata:\n  support-bundle-spec: %q\n  redactor-spec: %q\n", bundle+"---\n"+maskID, exclude)
	for _, tc := range []struct{ name, spec, rules, want string }{
		{"local rules before positional URL", srv.URL + "/positional", maskID, "password=***HIDDEN***; ***HIDDEN***=***HIDDEN***"},
		{"wrapped", bundle, wrapped, "password=original; customer_id=***HIDDEN***"},
		{"commented separator", bundle, exclude + "--- # custom rules\r\n" + maskID, "password=original; customer_id=***HIDDEN***"},
		{"upstream", strings.Replace(bundle, "spec:\n", "spec:\n  uri: "+srv.URL+"\n", 1), maskID, "password=***HIDDEN***; ***HIDDEN***=***HIDDEN***"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			spec := tc.spec
			if !strings.HasPrefix(spec, srv.URL) {
				spec = testutils.ServeFromFilePath(t, spec)
			}
			rules := testutils.ServeFromFilePath(t, tc.rules)
			viper.Set("redactors", []string{rules})
			sb, r, err := loadSpecs(t.Context(), []string{spec}, fake.NewSimpleClientset())
			require.NoError(t, err)
			cli, err := supportbundle.CollectSupportBundleFromSpec(&sb.Spec, r, options(true))
			require.NoError(t, err)
			check(t, cli.ArchivePath, tc.want)
			sdk, err := supportbundle.CollectSupportBundleFromURI(spec, []string{rules}, options(true))
			require.NoError(t, err)
			check(t, sdk.ArchivePath, tc.want)
			if tc.name == "wrapped" {
				raw, err := supportbundle.CollectSupportBundleFromURI(spec, nil, options(false))
				require.NoError(t, err)
				out := filepath.Join(t.TempDir(), "redacted.tar.gz")
				cmd := Redact()
				cmd.SetArgs([]string{rules, "--bundle", raw.ArchivePath, "--output", out})
				require.NoError(t, cmd.Execute())
				check(t, out, tc.want)
			}
		})
	}
}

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
