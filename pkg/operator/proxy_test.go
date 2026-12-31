package operator

import (
	"os"
	"strings"
	"testing"

	identitydeploy "github.com/replicatedhq/kots/pkg/identity/deploy"
	kotsadmobjects "github.com/replicatedhq/kots/pkg/kotsadm/objects"
	"github.com/replicatedhq/kots/pkg/kotsutil"
	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/util"
	"github.com/replicatedhq/kotskinds/apis/kots/v1beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

func TestProxySecret(t *testing.T) {
	t.Setenv("EMBEDDED_CLUSTER_ID", "")
	ctx := t.Context()
	const ns = "application"
	meta := metav1.ObjectMeta{Name: ns}
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	const httpProxy = "http://example:user%40pass@proxy:3128"
	secret, err := ensureProxySecret(ctx, client, meta, httpProxy, "")
	require.NoError(t, err)
	require.Equal(t, map[string][]byte{"HTTP_PROXY": []byte(httpProxy), "HTTPS_PROXY": {}}, secret.Data)
	require.Equal(t, ns, secret.Namespace)
	require.Equal(t, "velero", secret.Labels["kots.io/backup"])
	require.Equal(t, "true", secret.Labels["kots.io/kotsadm"])

	// Repair a previously managed Secret even when the credentials are unchanged.
	delete(secret.Labels, "kots.io/backup")
	secret.Labels["example.org/custom"] = "preserve"
	_, err = client.CoreV1().Secrets(ns).Update(ctx, secret, metav1.UpdateOptions{})
	require.NoError(t, err)
	secret, err = ensureProxySecret(ctx, client, meta, httpProxy, "")
	require.NoError(t, err)
	require.Equal(t, "velero", secret.Labels["kots.io/backup"])
	require.Equal(t, "preserve", secret.Labels["example.org/custom"])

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
	manifest, err := ensureProxySecrets(ctx, other, "example", []byte(strings.Replace(sdkProxyManifest, "namespace: app", "namespace: "+ns, 1)), "app", ns)
	require.ErrorContains(t, err, "refusing to overwrite")
	require.Empty(t, manifest)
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
	t.Setenv("EMBEDDED_CLUSTER_ID", "test-cluster")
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
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: "app", ResourceVersion: "17", Labels: map[string]string{proxySecretLabel: "true"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"HTTPS_PROXY": []byte("stale")},
	}
	client := fake.NewSimpleClientset(secret)
	rendered, err := ensureProxySecrets(ctx, client, "example", []byte(otherDeployment+"---\n"+unrelated+"---\n"+sdkProxyManifest), "parent", "target")
	require.NoError(t, err)
	require.Contains(t, string(rendered), otherDeployment)
	require.Contains(t, string(rendered), unrelated)
	require.NotContains(t, string(rendered), "test:updated")
	secrets, err := client.CoreV1().Secrets("").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, secrets.Items, 1)
	require.Equal(t, "app", secrets.Items[0].Namespace)
	require.Equal(t, "http://test:fallback@proxy:3128", string(secrets.Items[0].Data["HTTP_PROXY"]))
	require.Equal(t, "http://test:updated@proxy:3128", string(secrets.Items[0].Data["HTTPS_PROXY"]))
	var d appsv1.Deployment
	require.NoError(t, yaml.Unmarshal(util.ConvertToSingleDocs(rendered)[2], &d))
	require.Equal(t, "17", d.Spec.Template.Annotations[proxyVersionAnnotation])

	identity, err := identitydeploy.Render(ctx, identitydeploy.Options{
		NamePrefix: "example", Namespace: "example-dex",
		IdentitySpec: v1beta1.IdentitySpec{IdentityIssuerURL: "https://identity.example.com"},
		IdentityConfigSpec: v1beta1.IdentityConfigSpec{
			DexConnectors: v1beta1.DexConnectors{Value: []v1beta1.DexConnector{{Type: "oidc", ID: "example", Name: "test"}}},
		},
		ProxyEnv: map[string]string{"HTTPS_PROXY": os.Getenv("HTTPS_PROXY")},
	})
	require.NoError(t, err)
	dex := identity["deployment.yaml"]
	require.NotContains(t, string(dex), "test:updated")
	require.Contains(t, string(dex), "DEX_CLIENT_SECRET")
	fresh := fake.NewSimpleClientset()
	rendered, err = ensureProxySecrets(ctx, fresh, "example", dex, "", "target")
	require.NoError(t, err)
	require.Contains(t, string(rendered), proxyVersionAnnotation)
	_, err = fresh.CoreV1().Secrets("example-dex").Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.NoError(t, err)

	// The plain-manifest and Helm v1beta1 paths use the same references.
	for _, release := range []string{"", "parent"} {
		fresh := fake.NewSimpleClientset()
		rendered, err := ensureProxySecrets(ctx, fresh, "example", []byte(sdkProxyManifest), release, "target")
		require.NoError(t, err)
		require.Contains(t, string(rendered), proxyVersionAnnotation)
		sdkSecret, err := fresh.CoreV1().Secrets("app").Get(ctx, proxy.SecretName, metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, "infra", sdkSecret.Labels["replicated.com/disaster-recovery"])
		require.Equal(t, "admin-console", sdkSecret.Labels["replicated.com/disaster-recovery-chart"])
	}
}

func TestProxyVersionAcrossDeploys(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("HTTPS_PROXY", "http://test:first@proxy:3128")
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
	prepare := func() corev1.PodTemplateSpec {
		t.Helper()
		client.ClearActions()
		manifest, err := ensureProxySecrets(t.Context(), client, "example", []byte(sdkProxyManifest), "parent", "target")
		require.NoError(t, err)
		require.NotContains(t, string(manifest), "test:")
		var d appsv1.Deployment
		require.NoError(t, yaml.Unmarshal(manifest, &d))
		return d.Spec.Template
	}
	unchanged := func(want corev1.PodTemplateSpec) {
		t.Helper()
		require.Equal(t, want, prepare())
		require.Len(t, client.Actions(), 1)
		require.True(t, client.Actions()[0].Matches("get", "secrets"))
	}

	first := prepare()
	require.Equal(t, "17", first.Annotations[proxyVersionAnnotation])
	unchanged(first)

	t.Setenv("HTTPS_PROXY", "http://test:rotated@proxy:3128")
	rotated := prepare()
	require.Equal(t, "18", rotated.Annotations[proxyVersionAnnotation])
	// If Helm or kubectl failed after the Secret update, the retry must
	// still render the new template without another Secret write.
	unchanged(rotated)
	require.NotEqual(t, first, rotated)
}

func setupProxyCleanup(t *testing.T) {
	t.Helper()
	oldNamespace := util.PodNamespace
	util.PodNamespace = "admin"
	t.Cleanup(func() { util.PodNamespace = oldNamespace })
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(key, "")
	}
}

func TestCleanupProxySecrets(t *testing.T) {
	setupProxyCleanup(t)
	ctx := t.Context()
	const volumeConsumer = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: other-release
  namespace: app
spec:
  template:
    spec:
      volumes:
      - name: proxy
        projected:
          sources:
          - secret: {name: replicated-sdk-proxy}
      containers:
      - name: other
        volumeMounts:
        - {name: proxy, mountPath: /proxy}
`
	for _, tc := range []struct {
		name     string
		proxyURL string
		consumer string
		keep     bool
	}{
		{"proxy removed", "", "", false},
		{"credentials removed", "http://proxy:3128", "", false},
		{"other release still uses the Secret", "", sdkProxyManifest, true},
		{"other release mounts the Secret", "", volumeConsumer, true},
		{"authenticated proxy still configured", "http://user:password@proxy:3128", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", "http://user:previous@proxy:3128")
			client := fake.NewSimpleClientset(kotsadmobjects.KotsadmClusterRoleBinding("admin"))
			o := &Operator{k8sClientset: client}
			// The SDK overrides the release namespace. Cleanup must find
			// the Secret even when the post-renderer no longer runs.
			_, err := ensureProxySecrets(ctx, client, "", []byte(sdkProxyManifest), "parent", "release")
			require.NoError(t, err)
			secrets := client.CoreV1().Secrets("app")
			_, err = secrets.Get(ctx, proxy.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			t.Setenv("HTTPS_PROXY", tc.proxyURL)
			var sdk appsv1.Deployment
			require.NoError(t, yaml.Unmarshal([]byte(sdkProxyManifest), &sdk))
			deployments := client.AppsV1().Deployments("app")
			if tc.consumer != "" {
				var other appsv1.Deployment
				require.NoError(t, yaml.Unmarshal([]byte(tc.consumer), &other))
				other.Name = "other-sdk"
				_, err = deployments.Create(ctx, &other, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			sdk.Spec.Template.Spec.Containers[0].Env[0] = proxy.Env("HTTPS_PROXY", tc.proxyURL)
			_, err = deployments.Create(ctx, &sdk, metav1.CreateOptions{})
			require.NoError(t, err)
			o.cleanupProxySecrets(ctx, "example", &kotsutil.KotsKinds{})
			_, err = secrets.Get(ctx, proxy.SecretName, metav1.GetOptions{})
			if tc.keep {
				require.NoError(t, err)
			} else {
				require.True(t, apierrors.IsNotFound(err), "expected the old proxy Secret to be deleted, got %v", err)
			}
		})
	}
}

func TestCleanupProxySecretsNamespaced(t *testing.T) {
	setupProxyCleanup(t)
	ctx := t.Context()
	client := fake.NewSimpleClientset()
	o := &Operator{k8sClientset: client}
	previous := &kotsutil.KotsKinds{}
	previous.KotsApplication.Spec.AdditionalNamespaces = []string{"app", "foreign", "other-admin", "*"}
	for ns, labels := range map[string]map[string]string{
		"app":         {proxySecretLabel: "true", proxyOwnerLabel: "admin"},
		"outside":     {proxySecretLabel: "true", proxyOwnerLabel: "admin"},
		"foreign":     nil,
		"other-admin": {proxySecretLabel: "true", proxyOwnerLabel: "other"},
	} {
		_, err := client.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: proxy.SecretName, Namespace: ns, Labels: labels},
			Type:       corev1.SecretTypeOpaque,
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}
	o.cleanupProxySecrets(ctx, "example", previous)
	_, err := client.CoreV1().Secrets("app").Get(ctx, proxy.SecretName, metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err))
	for _, ns := range []string{"outside", "foreign", "other-admin"} {
		_, err := client.CoreV1().Secrets(ns).Get(ctx, proxy.SecretName, metav1.GetOptions{})
		require.NoError(t, err, ns)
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
