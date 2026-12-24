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
		"app/values.yaml":                  "my-sdk:\n  enabled: true\n  extraEnv:\n  - name: HTTP_PROXY\n    value: http://user:old-password@proxy:3128\n",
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
			require.NotContains(t, content, "old-password")
			require.NotContains(t, content, "new-password")
			require.NotContains(t, content, "encoded%40password")
		}
		var values map[string]struct {
			ExtraEnv []corev1.EnvVar
			Enabled  bool
		}
		require.NoError(t, yaml.Unmarshal([]byte(files["app/values.yaml"]), &values))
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
