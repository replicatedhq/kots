package upstream

import (
	"testing"

	"github.com/replicatedhq/kots/pkg/upstream/types"
	"github.com/replicatedhq/kots/pkg/util"
	"github.com/replicatedhq/kotskinds/pkg/licensewrapper"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

func TestRewriteSDKProxyArchive(t *testing.T) {
	// A configuration change starts with the upstream chart from the last version.
	chart, err := util.FilesToTGZ(map[string]string{
		"app/Chart.yaml":                   "name: app\nversion: 0.1.0\ndependencies:\n- name: replicated\n  alias: my-sdk\n",
		"app/charts/replicated/Chart.yaml": "name: replicated\nversion: 1.0.0\n",
		"app/values.yaml": `my-sdk:
  enabled: true
  extraEnv:
  - name: HTTP_PROXY
    value: http://user:old-password@proxy:3128
replicated:
  enabled: false
  vendorSetting: keep-me
  appID: app-id
  replicatedID: kotsadm-id
  isAirgap: false
  extraEnv:
  - name: HTTP_PROXY
    value: http://user:legacy-password@proxy:3128
  - name: HTTPS_PROXY
    value: http://user:legacy-password@proxy:3129
  - name: NO_PROXY
    value: .cluster.local
`,
	})
	require.NoError(t, err)
	u := &types.Upstream{ReplicatedChartNames: []string{"replicated"}, License: &licensewrapper.LicenseWrapper{}}
	opts := types.WriteOptions{
		HTTPProxyEnvValue:  "http://test:new-password@proxy:3128",
		HTTPSProxyEnvValue: "http://other:encoded%40password@proxy:3129",
		NoProxyEnvValue:    ".svc",
	}
	for range 2 {
		chart, err = configureChart(chart, u, opts)
		require.NoError(t, err)
		files, err := util.TGZToFiles(chart)
		require.NoError(t, err)
		for _, content := range files {
			require.NotContains(t, content, "legacy-password")
			require.NotContains(t, content, "old-password")
			require.NotContains(t, content, "new-password")
			require.NotContains(t, content, "encoded%40password")
		}
		var values map[string]struct {
			ExtraEnv      []corev1.EnvVar
			Enabled       bool
			VendorSetting string
		}
		require.NoError(t, yaml.Unmarshal([]byte(files["app/values.yaml"]), &values))
		require.Equal(t, "keep-me", values["replicated"].VendorSetting)
		require.Empty(t, values["replicated"].ExtraEnv)
		require.True(t, values["my-sdk"].Enabled)
		env := values["my-sdk"].ExtraEnv
		require.Len(t, env, 3)
		for i, key := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
			require.Equal(t, key, env[i].Name)
			require.Empty(t, env[i].Value)
			require.NotNil(t, env[i].ValueFrom)
			require.Equal(t, "replicated-sdk-proxy", env[i].ValueFrom.SecretKeyRef.Name)
			require.Equal(t, key, env[i].ValueFrom.SecretKeyRef.Key)
		}
		require.Equal(t, corev1.EnvVar{Name: "NO_PROXY", Value: ".svc"}, env[2])
	}
}

func TestPreserveVendorEnvUnderOriginalSDKName(t *testing.T) {
	const values = `replicated:
  extraEnv:
  - {name: HTTP_PROXY, value: http://internal}
  - {name: HTTPS_PROXY, value: https://internal}
  - {name: NO_PROXY, value: .local}
`
	got, err := configureChartValues([]byte(values), sdkChart{name: "replicated", key: "my-sdk", subchart: true},
		&types.Upstream{License: &licensewrapper.LicenseWrapper{}}, types.WriteOptions{})
	require.NoError(t, err)
	var configured map[string]struct{ ExtraEnv []corev1.EnvVar }
	require.NoError(t, yaml.Unmarshal(got, &configured))
	require.Equal(t, "http://internal", configured["replicated"].ExtraEnv[0].Value)
	require.Empty(t, configured["my-sdk"].ExtraEnv[0].Value)
}
