package operator

import (
	"strings"
	"testing"

	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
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

func TestProxySecretsForRenderedDeployments(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "http://test:fallback@proxy:3128")
	t.Setenv("HTTPS_PROXY", "http://test:updated@proxy:3128")
	const base = `apiVersion: apps/v1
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
	const manifest = base + `        - name: REPLICATED_NAMESPACE
          valueFrom:
            fieldRef: {fieldPath: metadata.namespace}
        - name: REPLICATED_POD_NAME
          valueFrom:
            fieldRef: {fieldPath: metadata.name}
`
	const unrelated = `apiVersion: example.io/v1
kind: Widget
metadata:
  name: replicated-sdk-proxy
spec:
  template: plain-string
`
	otherDeployment := strings.Replace(base, "namespace: app", "namespace: unrelated", 1)
	ctx := t.Context()
	var current appsv1.Deployment
	require.NoError(t, yaml.Unmarshal([]byte(manifest), &current))
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: "app", ResourceVersion: "17", Labels: map[string]string{proxySecretLabel: "true"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"HTTPS_PROXY": []byte("stale")},
	}
	client := fake.NewSimpleClientset(&current, secret)
	require.NoError(t, ensureProxySecrets(ctx, client, "example", []byte(otherDeployment), nil, map[string][]byte{"app/all.yaml": []byte(unrelated + "---\n" + manifest)}))
	secrets, err := client.CoreV1().Secrets("").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, secrets.Items, 1)
	require.Equal(t, "app", secrets.Items[0].Namespace)
	require.Equal(t, "http://test:fallback@proxy:3128", string(secrets.Items[0].Data["HTTP_PROXY"]))
	require.Equal(t, "http://test:updated@proxy:3128", string(secrets.Items[0].Data["HTTPS_PROXY"]))
	d, err := client.AppsV1().Deployments("app").Get(ctx, "custom-sdk", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "17", d.Spec.Template.Annotations["replicated.com/proxy-version"])

	dex := strings.NewReplacer("name: custom-sdk", "name: example-dex\n  labels: {kots.io/identity: example}", "namespace: app", "namespace: example-dex", "- name: replicated", "- name: dex").Replace(base)
	fresh := fake.NewSimpleClientset()
	require.NoError(t, ensureProxySecrets(ctx, fresh, "example", []byte(dex)))
	_, err = fresh.CoreV1().Secrets("example-dex").Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)

	// The plain-manifest and Helm v1beta1 paths use the same references.
	for _, withHelm := range []bool{false, true} {
		fresh := fake.NewSimpleClientset()
		var raw []byte
		var chart map[string][]byte
		if withHelm {
			chart = map[string][]byte{"deployment.yaml": []byte(manifest)}
		} else {
			raw = []byte(manifest)
		}
		require.NoError(t, ensureProxySecrets(ctx, fresh, "example", raw, chart))
		_, err := fresh.CoreV1().Secrets("app").Get(ctx, proxy.SecretName, metav1.GetOptions{})
		require.NoError(t, err)
	}
}
