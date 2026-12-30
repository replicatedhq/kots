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
	meta := metav1.ObjectMeta{Name: ns}
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	const httpProxy = "http://example:user%40pass@proxy:3128"
	secret, err := ensureProxySecret(ctx, client, meta, httpProxy, "")
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"HTTP_PROXY": []byte(httpProxy), "HTTPS_PROXY": {}}, secret.Data)
	require.Equal(t, ns, secret.Namespace)

	client.ClearActions()
	_, err = ensureProxySecret(ctx, client, meta, httpProxy, "")
	require.NoError(t, err)
	require.Len(t, client.Actions(), 1)
	require.Equal(t, "get", client.Actions()[0].GetVerb())

	_, err = ensureProxySecret(ctx, client, meta, "", "http://example:rotated@proxy:3128")
	require.NoError(t, err)
	saved, err := client.CoreV1().Secrets(ns).Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Empty(t, saved.Data["HTTP_PROXY"])
	require.Equal(t, "http://example:rotated@proxy:3128", string(saved.Data["HTTPS_PROXY"]))

	foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: ns}, Data: map[string][]byte{"unrelated": []byte("preserve")}}
	other := fake.NewSimpleClientset(foreign)
	_, err = ensureProxySecret(ctx, other, meta, httpProxy, "")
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
	pending, err := ensureProxySecrets(ctx, client, "example", []byte(otherDeployment+"---\n"+unrelated+"---\n"+sdkProxyManifest), "parent", "target")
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
	pending, err = ensureProxySecrets(ctx, fresh, "example", []byte(dex), "", "target")
	require.NoError(t, err)
	require.Len(t, pending, 1)
	_, err = fresh.CoreV1().Secrets("example-dex").Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)

	// The plain-manifest and Helm v1beta1 paths use the same references.
	for _, release := range []string{"", "parent"} {
		fresh := fake.NewSimpleClientset()
		pending, err := ensureProxySecrets(ctx, fresh, "example", []byte(sdkProxyManifest), release, "target")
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
				return ensureProxySecrets(ctx, client, "example", []byte(sdkProxyManifest), "parent", "target")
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

func TestHelmProxyNamespaceOwnership(t *testing.T) {
	const declared = `apiVersion: v1
kind: Namespace
metadata:
  name: app
  labels: {purpose: sdk}
  annotations: {example.org/custom: original}
`
	ctx := t.Context()
	for _, tc := range []struct {
		name, manifest  string
		existing, owned bool
	}{
		{name: "parent declares namespace after deployment", manifest: declared, owned: true},
		{name: "namespace declared by earlier chart", manifest: declared, existing: true},
		{name: "unrelated namespace", manifest: strings.Replace(declared, "name: app", "name: elsewhere", 1)},
		{name: "hook", manifest: strings.Replace(declared, "example.org/custom: original", "helm.sh/hook: pre-install", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if tc.existing {
				_, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
					Name: "app", Annotations: map[string]string{"meta.helm.sh/release-name": "foundation"},
				}}, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			_, err := ensureProxySecrets(ctx, client, "example", []byte(sdkProxyManifest+"---\n"+tc.manifest), "parent", "target")
			require.NoError(t, err)
			all, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, all.Items, 1)
			ns := all.Items[0]
			require.Equal(t, "app", ns.Name)
			switch {
			case tc.owned:
				require.Equal(t, "Helm", ns.Labels["app.kubernetes.io/managed-by"])
				require.Equal(t, "parent", ns.Annotations["meta.helm.sh/release-name"])
				require.Equal(t, "target", ns.Annotations["meta.helm.sh/release-namespace"])
				require.Equal(t, "sdk", ns.Labels["purpose"])
				require.Equal(t, "original", ns.Annotations["example.org/custom"])
			case tc.existing:
				require.Equal(t, map[string]string{"meta.helm.sh/release-name": "foundation"}, ns.Annotations)
				require.Empty(t, ns.Labels)
			default:
				require.Empty(t, ns.Labels)
				require.Empty(t, ns.Annotations)
			}
		})
	}
}
