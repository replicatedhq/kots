package client

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/replicatedhq/kots/pkg/util"
	"github.com/replicatedhq/kotskinds/apis/kots/v1beta1"
	"github.com/replicatedhq/kotskinds/apis/kots/v1beta2"
	"github.com/replicatedhq/kotskinds/pkg/helmchart"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const proxyDefaults = `license: should-not-copy
my-sdk:
  namespaceOverride: default-sdk
  extraEnv:
  - name: HTTP_PROXY
    valueFrom:
      secretKeyRef: {name: replicated-sdk-proxy, key: HTTP_PROXY}
  - name: NO_PROXY
    value: .svc
`

func TestSDKProxyValues(t *testing.T) {
	const env = `{"extraEnv":[{"name":"HTTP_PROXY","valueFrom":{"secretKeyRef":{"name":"replicated-sdk-proxy","key":"HTTP_PROXY"}}},{"name":"NO_PROXY","value":".svc"}]}`
	override, err := sdkProxyValues([]byte(proxyDefaults))
	require.NoError(t, err)
	require.JSONEq(t, `{"my-sdk":`+env+`}`, string(override))
	standalone := strings.SplitN(proxyDefaults, "my-sdk:\n", 2)[1]
	override, err = sdkProxyValues([]byte(standalone))
	require.NoError(t, err)
	require.JSONEq(t, env, string(override))
	override, err = sdkProxyValues([]byte(strings.Replace(proxyDefaults, "key: HTTP_PROXY", "key: OTHER", 1)))
	require.NoError(t, err)
	require.Empty(t, override)
}

func TestHelmProxyInstallOrderAndValues(t *testing.T) {
	for _, tc := range []struct {
		name               string
		flags              []string
		values             string
		override, implicit bool
	}{
		{name: "reuse defaults", flags: []string{"--reuse-values"}, values: "foo: bar", override: true},
		{name: "reuse config", flags: []string{"--reset-then-reuse-values=true"}, values: "{}", override: true},
		{name: "implicit reuse keeps namespace and replaces old extraEnv", values: "{}", override: true, implicit: true},
		{name: "set override", flags: []string{"--set", "my-sdk.namespaceOverride=effective"}, values: "{}"},
		{name: "vendor values", flags: []string{"--reuse-values=false"}, values: "foo: bar"},
		{name: "reset wins", flags: []string{"--reuse-values", "--reset-values"}, values: "{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := tc.flags
			root := t.TempDir()
			makeChart := func(name, defaults string, weight int64) *v1beta2.HelmChart {
				path := filepath.Join(root, name)
				require.NoError(t, os.Mkdir(path, 0700))
				archive, err := util.FilesToTGZ(map[string]string{
					name + "/Chart.yaml":  "name: " + name + "\nversion: 1.0.0\n",
					name + "/values.yaml": defaults,
				})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(path, name+"-1.0.0.tgz"), archive, 0600))
				require.NoError(t, os.WriteFile(filepath.Join(path, "values.yaml"), []byte(tc.values), 0600))
				return &v1beta2.HelmChart{
					TypeMeta: metav1.TypeMeta{APIVersion: "kots.io/v1beta2"},
					Spec:     v1beta2.HelmChartSpec{Chart: v1beta2.ChartIdentifier{Name: name, ChartVersion: "1.0.0"}, ReleaseName: name, Weight: weight},
				}
			}
			app := makeChart("app", proxyDefaults, 1)
			app.Spec.HelmUpgradeFlags = flags
			charts := []helmchart.HelmChartInterface{app, makeChart("foundation", "{}", -1)}
			dir := t.TempDir()
			t.Setenv("EVENTS", filepath.Join(dir, "events"))
			prev := helmBinary
			t.Cleanup(func() { helmBinary = prev })
			helmBinary = filepath.Join(dir, "helm")
			require.NoError(t, os.WriteFile(helmBinary, []byte(`#!/bin/sh
echo "$*" >> "$EVENTS"
case "$*" in
  *--dry-run=server*) echo '{"name":"app","namespace":"target","manifest":"namespace: effective","chart":{"values":{"password":"sensitive"}}}' ;;
esac
`), 0700))
			readEvents := func() []string {
				b, err := os.ReadFile(os.Getenv("EVENTS"))
				require.NoError(t, err)
				return strings.Split(strings.TrimSpace(string(b)), "\n")
			}
			c := &Client{TargetNamespace: util.AppNamespace()}
			prepared := false
			result, err := c.installWithHelm("", root, charts, func(name, ns string, manifest []byte) error {
				require.Equal(t, "app", name)
				require.Equal(t, "target", ns)
				require.Equal(t, "namespace: effective", string(manifest))
				events := readEvents()
				require.Len(t, events, 2)
				require.Contains(t, events[0], "upgrade -i foundation")
				require.Contains(t, events[1], "--dry-run=server --hide-secret -i app")
				prepared = true
				return nil
			})
			require.NoError(t, err)
			require.True(t, prepared)
			require.False(t, result.hasErr)
			require.Empty(t, result.multiStdout)
			events := readEvents()
			require.Len(t, events, 3)
			require.Equal(t, "upgrade --dry-run=server --hide-secret "+strings.TrimPrefix(events[2], "upgrade ")+" --output=json", events[1])
			require.Contains(t, events[2], strings.Join(flags, " "))
			if tc.implicit {
				require.Contains(t, events[2], "--reset-then-reuse-values")
			}
			if tc.override {
				override := filepath.Join(root, "app", "sdk-proxy-values.json")
				require.Contains(t, events[2], "-f "+override+" -f "+filepath.Join(root, "app", "values.yaml"))
				data, err := os.ReadFile(override)
				require.NoError(t, err)
				require.Contains(t, string(data), "replicated-sdk-proxy")
				require.NotContains(t, string(data), "should-not-copy")
			} else {
				require.NotContains(t, events[2], "--reset-then-reuse-values")
				require.NotContains(t, events[2], "sdk-proxy-values")
			}
			_, err = c.installWithHelm("", root, charts, func(string, string, []byte) error { return errors.New("cannot create secret") })
			require.ErrorContains(t, err, "cannot create secret")
			require.Len(t, readEvents(), 5, "must stop before installing the SDK")
		})
	}
}

func TestHelmProxyRenderedChartPreviewFailure(t *testing.T) {
	root := t.TempDir()
	chart := filepath.Join(root, "sdk")
	require.NoError(t, os.MkdirAll(filepath.Join(chart, "templates"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("name: sdk\nversion: 1.0.0\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(chart, "templates", "deployment.yaml"), []byte(proxyDefaults), 0600))
	charts := []helmchart.HelmChartInterface{&v1beta1.HelmChart{
		TypeMeta:   metav1.TypeMeta{APIVersion: "kots.io/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "sdk"},
		Spec:       v1beta1.HelmChartSpec{Chart: v1beta1.ChartIdentifier{Name: "sdk", ChartVersion: "1.0.0"}},
	}}

	prev := helmBinary
	t.Cleanup(func() { helmBinary = prev })
	helmBinary = filepath.Join(t.TempDir(), "helm")
	require.NoError(t, os.WriteFile(helmBinary, []byte(`#!/bin/sh
case "$*" in
  *--dry-run=server*)
    echo 'sensitive preview'
    echo 'sensitive values' >&2
    exit 1
    ;;
esac
`), 0700))
	c := &Client{TargetNamespace: util.AppNamespace()}
	_, err := c.installWithHelm(root, "", charts, func(string, string, []byte) error {
		t.Fatal("cannot prepare credentials from a failed preview")
		return nil
	})
	require.ErrorContains(t, err, "preview Helm release")
	require.NotContains(t, err.Error(), "sensitive")
}
