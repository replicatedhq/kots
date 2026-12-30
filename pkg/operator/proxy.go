package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"

	identitydeploy "github.com/replicatedhq/kots/pkg/identity/deploy"
	identitytypes "github.com/replicatedhq/kots/pkg/identity/types"
	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/util"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

const proxyVersionAnnotation = "replicated.com/proxy-version"

type proxyConsumer struct {
	namespace, name, version string
}

// Locate consumers in the final manifests. An SDK can be aliased, installed
// via either HelmChart API, or override the namespace of the parent chart.
// Never fan out credentials to the application's additional namespaces.
func ensureProxySecrets(ctx context.Context, client kubernetes.Interface, appSlug string, manifests []byte, releaseName, namespace string) ([]proxyConsumer, error) {
	if !bytes.Contains(manifests, []byte(proxy.SecretName)) {
		return nil, nil
	}
	consumers := map[string][]string{}
	namespaces := map[string]metav1.ObjectMeta{}
	for _, doc := range util.ConvertToSingleDocs(manifests) {
		if !bytes.Contains(doc, []byte(proxy.SecretName)) && (releaseName == "" || !bytes.Contains(doc, []byte("Namespace"))) {
			continue
		}
		var meta metav1.TypeMeta
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			return nil, fmt.Errorf("read proxy consumer type: %w", err)
		}
		if releaseName != "" && meta.APIVersion == "v1" && meta.Kind == "Namespace" {
			var ns corev1.Namespace
			if err := yaml.Unmarshal(doc, &ns); err != nil {
				return nil, fmt.Errorf("read release namespace: %w", err)
			}
			if ns.Annotations["helm.sh/hook"] == "" {
				namespaces[ns.Name] = helmNamespace(ns, releaseName, namespace)
			}
			continue
		}
		if meta.APIVersion != "apps/v1" || meta.Kind != "Deployment" {
			continue
		}
		var deployment appsv1.Deployment
		if err := yaml.Unmarshal(doc, &deployment); err != nil {
			return nil, fmt.Errorf("read proxy consumer: %w", err)
		}
		if !usesProxySecret(&deployment, appSlug) {
			continue
		}
		ns := deployment.Namespace
		if ns == "" {
			ns = namespace
		}
		consumers[ns] = append(consumers[ns], deployment.Name)
	}
	var pending []proxyConsumer
	for ns, names := range consumers {
		meta := namespaces[ns]
		meta.Name = ns
		secret, err := ensureProxySecret(ctx, client, meta, proxyValue("HTTP_PROXY"), proxyValue("HTTPS_PROXY"))
		if err != nil {
			return nil, fmt.Errorf("configure proxy in %s: %w", ns, err)
		}
		for _, name := range names {
			consumer := proxyConsumer{namespace: ns, name: name, version: secret.ResourceVersion}
			d, err := consumer.deployment(ctx, client, appSlug)
			if err != nil {
				return nil, err
			}
			if d == nil {
				// New installs and upgrades from inline values first consume
				// the Secret when DeployApp applies the new pod template.
				pending = append(pending, consumer)
				continue
			}
			if err := consumer.setVersion(ctx, client, d, true); err != nil {
				return nil, fmt.Errorf("refresh proxy environment in %s/%s: %w", ns, name, err)
			}
		}
	}
	return pending, nil
}

// A namespace declared in this release must already have Helm ownership
// when the real install finds it. Never relabel an existing namespace.
func helmNamespace(ns corev1.Namespace, releaseName, releaseNamespace string) metav1.ObjectMeta {
	labels := map[string]string{}
	maps.Copy(labels, ns.Labels)
	labels["app.kubernetes.io/managed-by"] = "Helm"
	annotations := map[string]string{}
	maps.Copy(annotations, ns.Annotations)
	annotations["meta.helm.sh/release-name"] = releaseName
	annotations["meta.helm.sh/release-namespace"] = releaseNamespace
	return metav1.ObjectMeta{Name: ns.Name, Labels: labels, Annotations: annotations}
}

func proxyValue(key string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return os.Getenv(strings.ToLower(key))
}

// The reserved Secret name alone must not cause credentials to be copied to
// an unrelated workload. The SDK's downward API fields survive chart aliases,
// name overrides and registry rewrites. Dex has a KOTS-owned name and namespace.
func usesProxySecret(d *appsv1.Deployment, appSlug string) bool {
	identity := d.Labels[identitydeploy.KotsIdentityLabelKey] == appSlug &&
		d.Namespace == identitytypes.Namespace(appSlug) && d.Name == identitytypes.DeploymentName(appSlug)
	for _, c := range d.Spec.Template.Spec.Containers {
		var hasProxy, sdkNamespace, sdkPod bool
		for _, e := range c.Env {
			if e.ValueFrom == nil {
				continue
			}
			switch e.Name {
			case "HTTP_PROXY", "HTTPS_PROXY":
				ref := e.ValueFrom.SecretKeyRef
				if ref != nil && ref.Name == proxy.SecretName && ref.Key == e.Name {
					hasProxy = true
				}
			case "REPLICATED_NAMESPACE":
				sdkNamespace = e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == "metadata.namespace"
			case "REPLICATED_POD_NAME":
				sdkPod = e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == "metadata.name"
			}
		}
		if hasProxy && ((sdkNamespace && sdkPod) || (identity && c.Name == "dex")) {
			return true
		}
	}
	return false
}

func (c proxyConsumer) deployment(ctx context.Context, client kubernetes.Interface, appSlug string) (*appsv1.Deployment, error) {
	d, err := client.AppsV1().Deployments(c.namespace).Get(ctx, c.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get proxy consumer %s/%s: %w", c.namespace, c.name, err)
	}
	if !usesProxySecret(d, appSlug) {
		return nil, nil
	}
	return d, nil
}

// The first pods already read the current Secret. Record their baseline on the
// Deployment itself so setting it doesn't cause another rollout.
func (c proxyConsumer) seedVersion(ctx context.Context, client kubernetes.Interface, appSlug string) error {
	d, err := c.deployment(ctx, client, appSlug)
	if err != nil || d == nil {
		return err
	}
	return c.setVersion(ctx, client, d, false)
}

// Compare the live version even if the Secret didn't change on this attempt.
// A previous attempt may have updated the Secret but failed to patch the pods.
func (c proxyConsumer) setVersion(ctx context.Context, client kubernetes.Interface, d *appsv1.Deployment, rollout bool) error {
	if d.Annotations[proxyVersionAnnotation] == c.version || d.Spec.Template.Annotations[proxyVersionAnnotation] == c.version {
		return nil
	}
	annotations := map[string]string{proxyVersionAnnotation: c.version}
	patch := map[string]any{"metadata": map[string]any{"annotations": annotations}}
	if rollout {
		patch["spec"] = map[string]any{"template": map[string]any{
			"metadata": map[string]any{"annotations": annotations},
		}}
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = client.AppsV1().Deployments(c.namespace).Patch(ctx, c.name, types.MergePatchType, data, metav1.PatchOptions{})
	return err
}

const proxySecretLabel = "replicated.com/sdk-proxy"

// The proxy is shared by SDK releases in this namespace. Never adopt a
// pre-existing Secret or write credentials to a Helm-managed manifest.
func ensureProxySecret(ctx context.Context, client kubernetes.Interface, meta metav1.ObjectMeta, httpProxy, httpsProxy string) (*corev1.Secret, error) {
	namespace := meta.Name
	secrets := client.CoreV1().Secrets(namespace)
	data := map[string][]byte{"HTTP_PROXY": []byte(httpProxy), "HTTPS_PROXY": []byte(httpsProxy)}
	secret, err := secrets.Get(ctx, proxy.SecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Helm and app identity can create their own namespace later in the deploy.
		if _, err := client.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: meta}, metav1.CreateOptions{})
			if err != nil && !apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("create namespace: %w", err)
			}
		}
		return secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: proxy.SecretName, Namespace: namespace,
				Labels: map[string]string{proxySecretLabel: "true"},
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("get SDK proxy Secret: %w", err)
	}
	if secret.Labels[proxySecretLabel] != "true" || secret.Type != corev1.SecretTypeOpaque {
		return nil, fmt.Errorf("refusing to overwrite unrelated Secret %s/%s", namespace, proxy.SecretName)
	}
	if maps.EqualFunc(secret.Data, data, bytes.Equal) {
		return secret, nil
	}
	secret.Data = data
	return secrets.Update(ctx, secret, metav1.UpdateOptions{})
}
