package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/replicatedhq/troubleshoot/internal/testutils"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/httputil"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	"github.com/replicatedhq/troubleshoot/pkg/supportbundle"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	testclient "k8s.io/client-go/kubernetes/fake"
)

func templSpec() string {
	return `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-1
spec:
  uri: $MY_URI
  collectors:
    - configMap:
        name: kube-root-ca.crt
        namespace: default
`
}

func Test_loadSupportBundleSpecsFromURIs(t *testing.T) {
	// Run a webserver to serve the spec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-2
spec:
  collectors:
    - clusterInfo: {}`))
	}))
	defer srv.Close()

	orig := strings.ReplaceAll(templSpec(), "$MY_URI", srv.URL)

	ctx := context.Background()
	kinds, err := loader.LoadSpecs(ctx, loader.LoadOptions{RawSpec: orig})
	require.NoError(t, err)
	require.NotNil(t, kinds)

	assert.Len(t, kinds.SupportBundlesV1Beta2, 1)
	assert.NotNil(t, kinds.SupportBundlesV1Beta2[0].Spec.Collectors[0].ConfigMap)
	err = loadSupportBundleSpecsFromURIs(ctx, kinds)
	require.NoError(t, err)

	require.Len(t, kinds.SupportBundlesV1Beta2, 1)
	assert.NotNil(t, kinds.SupportBundlesV1Beta2[0].Spec.Collectors[0].ClusterInfo)
}

func Test_loadMultipleSupportBundleSpecsWithNoURIs(t *testing.T) {
	ctx := context.Background()
	client := testclient.NewSimpleClientset()
	specs := []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-1
spec:
  collectors:
    - clusterInfo:{}`), testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-2
  spec:
    collectors:
      - clusterInfo: {}`)}

	sb, _, err := loadSpecs(ctx, specs, client)
	require.NoError(t, err)
	require.Len(t, sb.Spec.Collectors, 2)
}

func Test_loadMultipleSupportBundleSpecsWithURIs(t *testing.T) {
	ctx := context.Background()
	client := testclient.NewSimpleClientset()

	specFile := testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-file
spec:
  collectors:
    - logs:
        name: podlogs/kotsadm
        selector:
          - app=kotsadm
`)

	// Run a webserver to serve the spec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-uri
spec:
  collectors:
    - clusterInfo: {}`))
	}))
	defer srv.Close()

	orig := strings.ReplaceAll(templSpec(), "$MY_URI", srv.URL)
	specUri := testutils.ServeFromFilePath(t, orig)
	specs := []string{specFile, specUri}

	sb, _, err := loadSpecs(ctx, specs, client)
	require.NoError(t, err)
	assert.NotNil(t, sb.Spec.Collectors[0].Logs)
	assert.Nil(t, sb.Spec.Collectors[1].ConfigMap)      // original spec gone
	assert.NotNil(t, sb.Spec.Collectors[1].ClusterInfo) // new spec from URI
}

func Test_loadSupportBundleSpecsFromURIs_TimeoutError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second) // this will cause a timeout
	}))
	defer srv.Close()
	ctx := context.Background()

	kinds, err := loader.LoadSpecs(ctx, loader.LoadOptions{
		RawSpec: strings.ReplaceAll(templSpec(), "$MY_URI", srv.URL),
	})
	require.NoError(t, err)

	// Set the timeout on the http client to 500ms
	// The server sleeps for 2 seconds, so this should still timeout
	// supportbundle.LoadSupportBundleSpec does not yet use the context
	before := httputil.GetHttpClient().Timeout
	httputil.GetHttpClient().Timeout = 500 * time.Millisecond
	defer func() {
		// Reinstate the original timeout. Its a global var so we need to reset it
		httputil.GetHttpClient().Timeout = before
	}()

	beforeJSON, err := json.Marshal(kinds)
	require.NoError(t, err)

	err = loadSupportBundleSpecsFromURIs(ctx, kinds)
	require.NoError(t, err)

	afterJSON, err := json.Marshal(kinds)
	require.NoError(t, err)

	assert.JSONEq(t, string(beforeJSON), string(afterJSON))
}

func Test_loadSupportBundleSpecs(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		expected troubleshootv1beta2.SupportBundleSpec
	}{
		{
			name: "empty collectors array in spec, default collectors added",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  collectors: []
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				Collectors: []*troubleshootv1beta2.Collect{
					{
						ClusterInfo: &troubleshootv1beta2.ClusterInfo{},
					},
					{
						ClusterResources: &troubleshootv1beta2.ClusterResources{},
					},
				},
			},
		},
		{
			name: "no collectors defined in spec, default collectors added",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  analyzers: []
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				Collectors: []*troubleshootv1beta2.Collect{
					{
						ClusterInfo: &troubleshootv1beta2.ClusterInfo{},
					},
					{
						ClusterResources: &troubleshootv1beta2.ClusterResources{},
					},
				},
				Analyzers: []*troubleshootv1beta2.Analyze{},
			},
		},
		{
			name: "collectors present but defaults missing, default collectors added",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  collectors:
  - logs: {}
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				Collectors: []*troubleshootv1beta2.Collect{
					{
						Logs: &troubleshootv1beta2.Logs{},
					},
					{
						ClusterInfo: &troubleshootv1beta2.ClusterInfo{},
					},
					{
						ClusterResources: &troubleshootv1beta2.ClusterResources{},
					},
				},
			},
		},
		{
			name: "empty support bundle spec adds default collectors",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				Collectors: []*troubleshootv1beta2.Collect{
					{
						ClusterInfo: &troubleshootv1beta2.ClusterInfo{},
					},
					{
						ClusterResources: &troubleshootv1beta2.ClusterResources{},
					},
				},
			},
		},
		{
			name: "sb spec with host collectors does not add default collectors",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
  - cpu: {}
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				HostCollectors: []*troubleshootv1beta2.HostCollect{
					{
						CPU: &troubleshootv1beta2.CPU{},
					},
				},
			},
		},
		{
			name: "host collector spec with collectors does not add default collectors",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: HostCollector
spec:
  collectors:
  - cpu: {}
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				HostCollectors: []*troubleshootv1beta2.HostCollect{
					{
						CPU: &troubleshootv1beta2.CPU{},
					},
				},
			},
		},
		{
			name: "sb spec with host and in-cluster collectors adds default collectors",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
  - cpu: {}
  collectors:
  - logs: {}
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				HostCollectors: []*troubleshootv1beta2.HostCollect{
					{
						CPU: &troubleshootv1beta2.CPU{},
					},
				},
				Collectors: []*troubleshootv1beta2.Collect{
					{
						Logs: &troubleshootv1beta2.Logs{},
					},
					{
						ClusterInfo: &troubleshootv1beta2.ClusterInfo{},
					},
					{
						ClusterResources: &troubleshootv1beta2.ClusterResources{},
					},
				},
			},
		},
		{
			name: "sb spec with host collectors and empty in-cluster collectors does not default collectors",
			args: []string{testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors:
  - cpu: {}
  collectors: []
`)},
			expected: troubleshootv1beta2.SupportBundleSpec{
				HostCollectors: []*troubleshootv1beta2.HostCollect{
					{
						CPU: &troubleshootv1beta2.CPU{},
					},
				},
				Collectors: []*troubleshootv1beta2.Collect{},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			client := testclient.NewSimpleClientset()

			sb, _, err := loadSpecs(ctx, test.args, client)
			require.NoError(t, err)

			assert.Equal(t, test.expected, sb.Spec)
		})
	}
}

func Test_loadDuplicatedBundleSpecs(t *testing.T) {
	spec := testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb
spec:
  collectors:
  - helm: {}
  analyzers:
  - clusterVersion: {}
  hostCollectors:
  - cpu: {}
  hostAnalyzers:
  - cpu: {}
`)
	args := []string{spec, spec}

	ctx := context.Background()
	client := testclient.NewSimpleClientset()
	sb, _, err := loadSpecs(ctx, args, client)
	require.NoError(t, err)
	assert.Len(t, sb.Spec.Collectors, 1+2) // default clusterInfo + clusterResources
	assert.Len(t, sb.Spec.Analyzers, 1)
	assert.Len(t, sb.Spec.HostCollectors, 1)
	assert.Len(t, sb.Spec.HostAnalyzers, 1)
}

func Test_loadSpecsFromURL(t *testing.T) {
	// Run a webserver to serve the URI spec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb-2
spec:
  collectors:
    - logs:
        name: podlogs/kotsadm
        selector:
          - app=kotsadm`))
	}))
	defer srv.Close()

	// update URI spec with the server URL
	orig := strings.ReplaceAll(templSpec(), "$MY_URI", srv.URL)

	// now create a webserver to serve the spec with URI
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(orig))
	}))
	defer srv.Close()

	fileSpec := testutils.ServeFromFilePath(t, `
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
metadata:
  name: sb
spec:
  collectors:
    - helm: {}`)

	// test and ensure that URI spec is not loaded
	ctx := context.Background()
	client := testclient.NewSimpleClientset()
	sb, _, err := loadSpecs(ctx, []string{fileSpec, srv.URL}, client)
	require.NoError(t, err)
	assert.Len(t, sb.Spec.Collectors, 2+2)            // default + clusterInfo + clusterResources
	assert.NotNil(t, sb.Spec.Collectors[0].Helm)      // come from the file spec
	assert.NotNil(t, sb.Spec.Collectors[1].ConfigMap) // come from the original spec
	assert.Nil(t, sb.Spec.Collectors[1].Logs)         // come from the URI spec
}

func Test_loadInvalidURISpec(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`invalid spec`))
	}))
	defer srv.Close()

	// update URI spec with the server URL
	orig := strings.ReplaceAll(templSpec(), "$MY_URI", srv.URL)
	specFile := testutils.ServeFromFilePath(t, orig)

	ctx := context.Background()
	client := testclient.NewSimpleClientset()
	sb, _, err := loadSpecs(ctx, []string{specFile}, client)
	require.NoError(t, err)
	assert.Len(t, sb.Spec.Collectors, 3)              // default + clusterInfo + clusterResources
	assert.NotNil(t, sb.Spec.Collectors[0].ConfigMap) // come from the original spec
}

func TestCollectTimeoutFlag(t *testing.T) {
	const defaultCollectTimeout = 30

	// Parse flags and bind to viper without running the full command (avoids k8s connection).
	// This verifies the flag is defined and viper receives the correct value.
	bindFlagsFromArgs := func(t *testing.T, args []string) {
		t.Helper()
		cmd := RootCmd()
		require.NoError(t, cmd.Flags().Parse(args))
		if cmd.PersistentPreRun != nil {
			cmd.PersistentPreRun(cmd, nil)
		}
	}

	t.Run("default value when flag not set", func(t *testing.T) {
		bindFlagsFromArgs(t, []string{})
		actualTimeout := viper.GetInt("remote-host-collect-timeout")
		assert.Equal(t, defaultCollectTimeout, actualTimeout, "remote-host-collect-timeout should default to 30 seconds")
	})

	t.Run("custom value when flag set", func(t *testing.T) {
		bindFlagsFromArgs(t, []string{"--remote-host-collect-timeout=90"})
		actualTimeout := viper.GetInt("remote-host-collect-timeout")
		assert.Equal(t, 90, actualTimeout, "remote-host-collect-timeout should be 90 when --remote-host-collect-timeout=90 is passed")
	})
}

func TestParseMetadataFlag(t *testing.T) {
	tests := []struct {
		name    string
		values  []string
		want    map[string]string
		wantErr bool
	}{
		{
			name:   "nil input",
			values: nil,
			want:   nil,
		},
		{
			name:   "empty input",
			values: []string{},
			want:   nil,
		},
		{
			name:   "single pair",
			values: []string{"env=staging"},
			want:   map[string]string{"env": "staging"},
		},
		{
			name:   "multiple pairs",
			values: []string{"env=staging", "version=1.2.3"},
			want:   map[string]string{"env": "staging", "version": "1.2.3"},
		},
		{
			name:   "value contains equals",
			values: []string{"config=key=value"},
			want:   map[string]string{"config": "key=value"},
		},
		{
			name:    "missing equals",
			values:  []string{"noequals"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMetadataFlag(tt.values)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestDryRunPreservesExclusionOnlySpecs(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n  builtinRedactors: {excludeFiles: "
	bundle := testutils.ServeFromFilePath(t, "apiVersion: troubleshoot.sh/v1beta2\nkind: SupportBundle\n---\n"+header+"['exports/*.log']}")
	extra := testutils.ServeFromFilePath(t, header+"['other.log']}")
	client := testclient.NewSimpleClientset()
	viper.Set("redactors", []string{extra})
	sb, rules, err := loadSpecs(t.Context(), []string{bundle}, client)
	require.NoError(t, err)
	out, err := dryRunYAML(sb, rules)
	require.NoError(t, err)
	viper.Reset()
	_, got, err := loadSpecs(t.Context(), []string{testutils.ServeFromFilePath(t, out)}, client)
	require.NoError(t, err)
	require.NotNil(t, got.Spec.BuiltinRedactors)
	require.Equal(t, []string{"exports/*.log", "other.log"}, got.Spec.BuiltinRedactors.ExcludeFiles)
}

func TestLoadLegacyRedactorWithUnrelatedResources(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	const manifest = `apiVersion: troubleshoot.replicated.com/v1beta2
kind: Redactor
spec:
  extra: ignored
  redactors: [{removals: {values: [customer]}}]
---
apiVersion: other.example/v1
kind: Redactor
spec: {unrelated: true}
---
apiVersion: troubleshoot.sh/v1beta2
kind: SupportBundle
spec:
  hostCollectors: [{hostOS: {}}]
---
apiVersion: v1
kind: ConfigMap
data:
  preflight.yaml: "['network', 'storage']"
---
apiVersion: troubleshoot.sh/v1beta3
kind: Preflight
spec:
  collectors:
    - postgres:
        uri:
          valueFrom:
            secretKeyRef: {name: db, key: uri}
`
	path := testutils.ServeFromFilePath(t, manifest)
	_, r, err := loadSpecs(t.Context(), []string{path}, testclient.NewSimpleClientset())
	require.NoError(t, err)
	require.Len(t, r.Spec.Redactors, 1)
	require.Equal(t, []string{"customer"}, r.Spec.Redactors[0].Removals.Values)
	_, err = supportbundle.GetSupportBundleFromURI(path)
	require.NoError(t, err)
	sdk, err := supportbundle.GetRedactorFromURI(path)
	require.NoError(t, err)
	require.Equal(t, r.Spec, sdk.Spec)
}

func TestLoadSpecsRejectsInvalidRedactors(t *testing.T) {
	const bundle = "apiVersion: troubleshoot.sh/v1beta2\nkind: SupportBundle\n"
	const header = "apiVersion: troubleshoot.sh/v1beta2\nkind: Redactor\nspec:\n"
	const exclusion = header + "  builtinRedactors: {excludeFiles: ['*.log']}\n"
	const invalid = exclusion + "---\n" + header + "  redactors: [{removals: {values: sensitive}}]\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(bundle + "---\n" + invalid))
	}))
	defer srv.Close()
	for _, tc := range []struct{ name, spec, rules string }{
		{"scalar exclusion", bundle, header + "  builtinRedactors: {excludeFiles: '*.log'}\n  redactors: [{removals: {values: [sensitive]}}]"},
		{"malformed custom rule", bundle, invalid},
		{"malformed YAML", bundle, exclusion + "---\n" + header + "  redactors: [sensitive"},
		{"truncated custom rule", bundle, exclusion + "---\nspec:\n  redactors: [sensitive"},
		{"missing kind", bundle, exclusion + "---\napiVersion: troubleshoot.sh/v1beta2\nspec: {redactors: []}"},
		{"empty source", bundle, "\n"},
		{"embedded", bundle + "---\n" + invalid, ""},
		{"explicit URL", bundle, srv.URL},
		{"upstream", bundle + "spec:\n  uri: " + srv.URL, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			if tc.rules != "" {
				if tc.rules != srv.URL {
					tc.rules = testutils.ServeFromFilePath(t, tc.rules)
				}
				viper.Set("redactors", []string{tc.rules})
			}
			_, _, err := loadSpecs(t.Context(), []string{testutils.ServeFromFilePath(t, tc.spec)}, testclient.NewSimpleClientset())
			require.ErrorContains(t, err, "Redactor")
			require.NotContains(t, err.Error(), "sensitive")
		})
	}
}
