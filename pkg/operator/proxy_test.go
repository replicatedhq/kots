package operator

import (
	"errors"
	"strings"
	"testing"

	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

func TestProxySecret(t *testing.T) {
	ctx := t.Context()
	const ns = "application"
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	const httpProxy = "http://example:user%40pass@proxy:3128"
	secret, err := ensureProxySecret(ctx, client, ns, httpProxy, "")
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"HTTP_PROXY": []byte(httpProxy), "HTTPS_PROXY": {}}, secret.Data)
	require.Equal(t, ns, secret.Namespace)

	client.ClearActions()
	_, err = ensureProxySecret(ctx, client, ns, httpProxy, "")
	require.NoError(t, err)
	require.Len(t, client.Actions(), 1)
	require.Equal(t, "get", client.Actions()[0].GetVerb())

	_, err = ensureProxySecret(ctx, client, ns, "", "http://example:rotated@proxy:3128")
	require.NoError(t, err)
	saved, err := client.CoreV1().Secrets(ns).Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Empty(t, saved.Data["HTTP_PROXY"])
	require.Equal(t, "http://example:rotated@proxy:3128", string(saved.Data["HTTPS_PROXY"]))

	foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: ns}, Data: map[string][]byte{"unrelated": []byte("preserve")}}
	other := fake.NewSimpleClientset(foreign)
	_, err = ensureProxySecret(ctx, other, ns, httpProxy, "")
	require.ErrorContains(t, err, "refusing to overwrite")
	require.Len(t, other.Actions(), 1)
}

const proxyDeploymentBase = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: custom-sdk
  namespace: app
spec:
  template:
    spec:
      containers:
      - name: replicated
        env:
        - name: HTTPS_PROXY
          valueFrom:
            secretKeyRef:
              name: replicated-sdk-proxy
              key: HTTPS_PROXY
`
const sdkProxyManifest = proxyDeploymentBase + `        - name: REPLICATED_NAMESPACE
          valueFrom:
            fieldRef: {fieldPath: metadata.namespace}
        - name: REPLICATED_POD_NAME
          valueFrom:
            fieldRef: {fieldPath: metadata.name}
`

func TestProxySecretsForRenderedDeployments(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "http://test:fallback@proxy:3128")
	t.Setenv("HTTPS_PROXY", "http://test:updated@proxy:3128")
	const unrelated = `apiVersion: example.io/v1
kind: Widget
metadata:
  name: replicated-sdk-proxy
spec:
  template: plain-string
`
	otherDeployment := strings.Replace(proxyDeploymentBase, "namespace: app", "namespace: unrelated", 1)
	ctx := t.Context()
	var current appsv1.Deployment
	require.NoError(t, yaml.Unmarshal([]byte(sdkProxyManifest), &current))
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: "app", ResourceVersion: "17", Labels: map[string]string{proxySecretLabel: "true"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"HTTPS_PROXY": []byte("stale")},
	}
	client := fake.NewSimpleClientset(&current, secret)
	pending, err := ensureProxySecrets(ctx, client, "example", []byte(otherDeployment), nil, map[string][]byte{"app/all.yaml": []byte(unrelated + "---\n" + sdkProxyManifest)})
	require.NoError(t, err)
	require.Empty(t, pending)
	secrets, err := client.CoreV1().Secrets("").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, secrets.Items, 1)
	require.Equal(t, "app", secrets.Items[0].Namespace)
	require.Equal(t, "http://test:fallback@proxy:3128", string(secrets.Items[0].Data["HTTP_PROXY"]))
	require.Equal(t, "http://test:updated@proxy:3128", string(secrets.Items[0].Data["HTTPS_PROXY"]))
	d, err := client.AppsV1().Deployments("app").Get(ctx, "custom-sdk", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "17", d.Spec.Template.Annotations["replicated.com/proxy-version"])

	dex := strings.NewReplacer("name: custom-sdk", "name: example-dex\n  labels: {kots.io/identity: example}", "namespace: app", "namespace: example-dex", "- name: replicated", "- name: dex").Replace(proxyDeploymentBase)
	fresh := fake.NewSimpleClientset()
	pending, err = ensureProxySecrets(ctx, fresh, "example", []byte(dex))
	require.NoError(t, err)
	require.Len(t, pending, 1)
	_, err = fresh.CoreV1().Secrets("example-dex").Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)

	// The plain-manifest and Helm v1beta1 paths use the same references.
	for _, withHelm := range []bool{false, true} {
		fresh := fake.NewSimpleClientset()
		var raw []byte
		var chart map[string][]byte
		if withHelm {
			chart = map[string][]byte{"deployment.yaml": []byte(sdkProxyManifest)}
		} else {
			raw = []byte(sdkProxyManifest)
		}
		pending, err := ensureProxySecrets(ctx, fresh, "example", raw, chart)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		_, err = fresh.CoreV1().Secrets("app").Get(ctx, proxy.SecretName, metav1.GetOptions{})
		require.NoError(t, err)
	}
}

func TestProxyVersionAcrossDeploys(t *testing.T) {
	for _, initial := range []string{"fresh install", "upgrade from inline proxy"} {
		t.Run(initial, func(t *testing.T) {
			const url = "http://test:first@proxy:3128"
			t.Setenv("HTTP_PROXY", "")
			t.Setenv("http_proxy", "")
			t.Setenv("HTTPS_PROXY", url)
			ctx := t.Context()
			client := fake.NewSimpleClientset()
			// The fake API doesn't assign resource versions.
			client.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
				a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).ResourceVersion = "17"
				return false, nil, nil
			})
			client.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
				a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).ResourceVersion = "18"
				return false, nil, nil
			})
			var desired appsv1.Deployment
			require.NoError(t, yaml.Unmarshal([]byte(sdkProxyManifest), &desired))
			deployments := client.AppsV1().Deployments(desired.Namespace)
			if initial == "upgrade from inline proxy" {
				old := desired.DeepCopy()
				old.Spec.Template.Spec.Containers[0].Env[0] = corev1.EnvVar{Name: "HTTPS_PROXY", Value: url}
				_, err := deployments.Create(ctx, old, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			prepare := func() ([]proxyConsumer, error) {
				client.ClearActions()
				return ensureProxySecrets(ctx, client, "example", nil, map[string][]byte{"app/all.yaml": []byte(sdkProxyManifest)})
			}
			unchanged := func() {
				t.Helper()
				pending, err := prepare()
				require.NoError(t, err)
				require.Empty(t, pending)
				for _, a := range client.Actions() {
					require.Equal(t, "get", a.GetVerb(), a.GetResource().Resource)
				}
			}

			pending, err := prepare()
			require.NoError(t, err)
			require.Len(t, pending, 1)
			// Simulate DeployApp applying the first Secret-backed pod template.
			if initial == "fresh install" {
				_, err = deployments.Create(ctx, &desired, metav1.CreateOptions{})
			} else {
				_, err = deployments.Update(ctx, &desired, metav1.UpdateOptions{})
			}
			require.NoError(t, err)
			require.NoError(t, pending[0].seedVersion(ctx, client, "example"))
			live, err := deployments.Get(ctx, desired.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, "17", live.Annotations[proxyVersionAnnotation])
			require.Equal(t, desired.Spec.Template, live.Spec.Template)
			unchanged()

			// A failed rollout after a successful Secret update must be retried
			// even when the next attempt finds the new credentials already stored.
			t.Setenv("HTTPS_PROXY", "http://test:rotated@proxy:3128")
			failOnce := true
			client.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				if failOnce {
					failOnce = false
					return true, nil, errors.New("patch failed")
				}
				return false, nil, nil
			})
			_, err = prepare()
			require.ErrorContains(t, err, "patch failed")
			pending, err = prepare()
			require.NoError(t, err)
			require.Empty(t, pending)
			for _, a := range client.Actions() {
				require.False(t, a.Matches("update", "secrets"))
			}
			live, err = deployments.Get(ctx, desired.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, "18", live.Spec.Template.Annotations[proxyVersionAnnotation])
			unchanged()
		})
	}
}
