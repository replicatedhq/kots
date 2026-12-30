package client

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/util"
	"github.com/replicatedhq/kotskinds/apis/kots/v1beta1"
	"github.com/replicatedhq/kotskinds/pkg/helmchart"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/cli/values"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/postrenderer"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func TestStandaloneSDKProxyValues(t *testing.T) {
	ref := map[string]any{"name": proxy.SecretName, "key": "HTTPS_PROXY"}
	env := []any{
		map[string]any{"name": "HTTP_PROXY", "value": ""},
		map[string]any{"name": "HTTPS_PROXY", "valueFrom": map[string]any{"secretKeyRef": ref}},
		map[string]any{"name": "NO_PROXY", "value": ".svc"},
	}
	defaults := map[string]any{
		"replicatedID": "id", "appID": "app", "isAirgap": false,
		"license": "private", "extraEnv": env,
	}
	override, err := sdkProxyValues(defaults)
	require.NoError(t, err)
	var values map[string]any
	require.NoError(t, json.Unmarshal(override, &values))
	require.Equal(t, map[string]any{"extraEnv": env}, values)

	for _, flags := range [][]string{
		{"--set", "extraEnv[0].name=VENDOR,extraEnv[0].value=custom"},
		{"--set-json", `extraEnv[0]={"name":"VENDOR","value":"custom"}`},
		{"--set-literal=extraEnv[0].name=VENDOR", "--set-file", "extraEnv[0].value=/only-read-by-helm"},
	} {
		dir := orderedDir{proxyValues: override, UpgradeFlags: flags}
		args, err := proxyValueArgs(dir, filepath.Join(t.TempDir(), "values.yaml"))
		require.NoError(t, err)
		require.Empty(t, args, "standalone SDK should use the vendor list for %v", flags)
	}

	ref["key"] = "VENDOR_PROXY"
	override, err = sdkProxyValues(defaults)
	require.NoError(t, err)
	require.Empty(t, override)
}

// Use Helm's own install and upgrade actions so a change to defaults alone
// cannot pass this test when a previous release would supply the proxy.
func TestHelmSDKProxyUpgrades(t *testing.T) {
	const legacy = "http://test:previous-password@proxy"
	const authenticated = "http://test:current-password@proxy"
	const public = "http://proxy"
	const setEnv = "my-sdk.extraEnv[0].name=VENDOR,my-sdk.extraEnv[0].value=keep"
	const vendorEnv = "my-sdk: {namespaceOverride: another, extraEnv: [{name: VENDOR, value: keep}]}"
	reuse := []string{"--reuse-values"}
	const deployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: sdk
  namespace: {{ .Values.namespaceOverride | default .Release.Namespace }}
spec:
  template:
    spec:
      containers:
      - name: replicated
        env: {{ .Values.extraEnv | toJson }}
`
	for _, tc := range []struct {
		name          string
		flags         []string
		steps         []string
		vendorValues  string
		wantNamespace string
		wantVendorEnv bool
	}{
		{"replace inline directly", reuse, []string{public}, "{}", "custom", false},
		{"remove inline directly", reuse, []string{""}, "{}", "custom", false},
		{"explicit reuse", reuse, []string{authenticated, public, ""}, "{}", "custom", false},
		{"implicit reuse", nil, []string{authenticated, "", public}, "{}", "custom", false},
		{"current vendor override", reuse, []string{authenticated}, vendorEnv, "another", true},
		{"indexed override", []string{"--set", setEnv}, []string{authenticated}, "{}", "target", true},
		{"indexed override with reuse", []string{"--reuse-values", "--set-string=" + setEnv}, []string{authenticated}, "{}", "custom", true},
		{"unrelated override with reuse", []string{"--reuse-values", "--set", "extraEnv[0].name=OTHER"}, []string{authenticated}, "{}", "custom", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := action.NewConfiguration()
			cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
			cfg.Releases = storage.Init(driver.NewMemory())
			cfg.Capabilities = common.DefaultCapabilities
			root := t.TempDir()
			path := filepath.Join(root, "parent.tgz")
			vendor := filepath.Join(root, "values.yaml")
			require.NoError(t, os.WriteFile(vendor, []byte(tc.vendorValues), 0600))

			for i, url := range append([]string{legacy}, tc.steps...) {
				env := []corev1.EnvVar{proxy.Env("HTTP_PROXY", url), proxy.Env("HTTPS_PROXY", url), proxy.Env("NO_PROXY", ".svc")}
				if i == 0 {
					for j := range 2 {
						env[j] = corev1.EnvVar{Name: env[j].Name, Value: legacy}
					}
				}
				defaults, err := yaml.Marshal(map[string]any{"my-sdk": map[string]any{
					"replicatedID": "id", "appID": "app", "isAirgap": false,
					"license": "vendor-license", "extraEnv": env,
				}})
				require.NoError(t, err)
				archive, err := util.FilesToTGZ(map[string]string{
					"parent/Chart.yaml":                                  "apiVersion: v2\nname: parent\nversion: 1.0.0\ndependencies:\n- name: replicated\n  alias: my-sdk\n  version: 1.0.0\n",
					"parent/values.yaml":                                 string(defaults),
					"parent/charts/replicated/Chart.yaml":                "apiVersion: v2\nname: replicated\nversion: 1.0.0\n",
					"parent/charts/replicated/templates/deployment.yaml": deployment,
				})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, archive, 0600))
				ch, err := loader.Load(path)
				require.NoError(t, err)
				if i == 0 {
					install := action.NewInstall(cfg)
					install.ReleaseName, install.Namespace = "app", "target"
					_, err = install.Run(ch, map[string]any{"my-sdk": map[string]any{"namespaceOverride": "custom"}})
					require.NoError(t, err)
					continue
				}
				dir, err := readChartArchive(path, true)
				require.NoError(t, err)
				require.NotContains(t, string(dir.proxyValues), "vendor-license")
				require.Equal(t, url == authenticated, dir.needsProxy)
				dir.UpgradeFlags = tc.flags
				args, err := proxyValueArgs(dir, vendor)
				require.NoError(t, err)
				upgrade := action.NewUpgrade(cfg)
				upgrade.Namespace = "target"
				var opts values.Options
				flags := pflag.NewFlagSet("upgrade", pflag.ContinueOnError)
				flags.StringSliceVarP(&opts.ValueFiles, "values", "f", nil, "")
				flags.StringArrayVar(&opts.Values, "set", nil, "")
				flags.StringArrayVar(&opts.StringValues, "set-string", nil, "")
				flags.BoolVar(&upgrade.ReuseValues, "reuse-values", false, "")
				flags.BoolVar(&upgrade.ResetThenReuseValues, "reset-then-reuse-values", false, "")
				require.NoError(t, flags.Parse(append(append(args, "-f", vendor), dir.UpgradeFlags...)))
				input, err := opts.MergeValues(nil)
				require.NoError(t, err)
				result, err := upgrade.Run("app", ch, input)
				require.NoError(t, err)
				manifest := result.(*release.Release).Manifest
				require.NotContains(t, manifest, "password")
				var d appsv1.Deployment
				require.NoError(t, yaml.Unmarshal([]byte(manifest), &d))
				if tc.wantVendorEnv {
					env = []corev1.EnvVar{{Name: "VENDOR", Value: "keep"}}
				}
				require.Equal(t, tc.wantNamespace, d.Namespace)
				require.Equal(t, env, d.Spec.Template.Spec.Containers[0].Env, "upgrade %d", i)
			}
		})
	}
}

// Helm supports one post-renderer. Refuse a conflicting flag before
// invoking Helm so an SDK cannot be installed without its required Secret.
func TestHelmProxyPostRenderer(t *testing.T) {
	root := t.TempDir()
	chart := filepath.Join(root, "app")
	require.NoError(t, os.MkdirAll(filepath.Join(chart, "templates"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("name: app\nversion: 1.0.0"), 0600))
	template := filepath.Join(chart, "templates", "deployment.yaml")
	require.NoError(t, os.WriteFile(template, []byte("secretKeyRef: {name: replicated-sdk-proxy, key: HTTPS_PROXY}"), 0600))
	charts := []helmchart.HelmChartInterface{&v1beta1.HelmChart{
		TypeMeta:   metav1.TypeMeta{APIVersion: "kots.io/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "app"},
		Spec:       v1beta1.HelmChartSpec{Chart: v1beta1.ChartIdentifier{Name: "app", ChartVersion: "1.0.0"}},
	}}
	dirs, err := getSortedCharts(root, "", charts, "target", false)
	require.NoError(t, err)
	require.Len(t, dirs, 1)
	dir := dirs[0]
	require.True(t, dir.needsProxy)
	plugins, err := proxyPostRenderer(t.TempDir(), dir)
	require.NoError(t, err)
	t.Setenv("HELM_PLUGINS", plugins)
	_, err = postrenderer.NewPostRendererPlugin(cli.New(), "kots-sdk-proxy")
	require.NoError(t, err)

	for _, flag := range []string{"--post-renderer=vendor", "--dry-run=server"} {
		dir.UpgradeFlags = []string{flag}
		_, err = proxyPostRenderer(t.TempDir(), dir)
		require.ErrorContains(t, err, "cannot be combined")
	}
}
