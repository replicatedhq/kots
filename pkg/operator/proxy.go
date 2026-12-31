package operator

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	identitydeploy "github.com/replicatedhq/kots/pkg/identity/deploy"
	identitytypes "github.com/replicatedhq/kots/pkg/identity/types"
	"github.com/replicatedhq/kots/pkg/k8sutil"
	kotsadmtypes "github.com/replicatedhq/kots/pkg/kotsadm/types"
	"github.com/replicatedhq/kots/pkg/kotsutil"
	"github.com/replicatedhq/kots/pkg/logger"
	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/util"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes"
	podutil "k8s.io/kubernetes/pkg/api/v1/pod"
	kyaml "sigs.k8s.io/kustomize/kyaml/yaml"
	"sigs.k8s.io/yaml"
)

const proxyVersionAnnotation = "replicated.com/proxy-version"

// PostRenderProxy runs as a Helm post-renderer in the kotsadm binary.
// Helm supplies the final manifests after processing the release's values,
// dependencies and CRDs, but before sending the workloads to Kubernetes.
func PostRenderProxy(ctx context.Context, releaseName, namespace string, in io.Reader, out io.Writer) error {
	manifests, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	client, err := k8sutil.GetClientset()
	if err != nil {
		return err
	}
	manifests, err = ensureProxySecrets(ctx, client, "", manifests, releaseName, namespace)
	if err != nil {
		return err
	}
	_, err = out.Write(manifests)
	return err
}

// Locate consumers in the final manifests. An SDK can be aliased, installed
// via either HelmChart API, or override the namespace of the parent chart.
// Never fan out credentials to the application's additional namespaces.
func ensureProxySecrets(ctx context.Context, client kubernetes.Interface, appSlug string, manifests []byte, releaseName, namespace string) ([]byte, error) {
	if !bytes.Contains(manifests, []byte(proxy.SecretName)) {
		return manifests, nil
	}
	docs := util.ConvertToSingleDocs(manifests)
	consumers := map[string][]int{}
	namespaces := map[string]metav1.ObjectMeta{}
	for i, doc := range docs {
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
		consumers[ns] = append(consumers[ns], i)
	}
	if len(consumers) == 0 {
		return manifests, nil
	}
	for ns, indexes := range consumers {
		meta := namespaces[ns]
		meta.Name = ns
		secret, err := ensureProxySecret(ctx, client, meta, proxyValue("HTTP_PROXY"), proxyValue("HTTPS_PROXY"))
		if err != nil {
			return nil, fmt.Errorf("configure proxy in %s: %w", ns, err)
		}
		// Make rotation part of the normal apply. An unchanged Secret gives
		// the same template, even after a failed install or rollout retry.
		for _, i := range indexes {
			d, err := kyaml.Parse(string(docs[i]))
			if err != nil {
				return nil, err
			}
			if err := d.PipeE(kyaml.Lookup("spec", "template"), kyaml.SetAnnotation(proxyVersionAnnotation, secret.ResourceVersion)); err != nil {
				return nil, err
			}
			doc, err := d.String()
			if err != nil {
				return nil, err
			}
			docs[i] = []byte(doc)
		}
	}
	return bytes.Join(docs, []byte("\n---\n")), nil
}

// A namespace declared in this release must already have Helm ownership
// when the real install finds it. Never relabel an existing namespace.
func helmNamespace(ns corev1.Namespace, releaseName, releaseNamespace string) metav1.ObjectMeta {
	labels := map[string]string{}
	maps.Copy(labels, ns.Labels)
	labels["app.kubernetes.io/managed-by"] = "Helm"
	annotations := map[string]string{}
	maps.Copy(annotations, ns.Annotations)
	delete(annotations, "postrenderer.helm.sh/postrender-filename")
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
	identity := appSlug != "" && d.Labels[identitydeploy.KotsIdentityLabelKey] == appSlug &&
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

const (
	proxySecretLabel = "replicated.com/sdk-proxy"
	proxyOwnerLabel  = "kots.io/kotsadm-deploy-namespace"
)

func proxySecretOwnerLabels() labels.Set {
	return labels.Set{proxySecretLabel: "true", proxyOwnerLabel: util.PodNamespace}
}

// The proxy is shared by SDK releases in this namespace. Never adopt a
// pre-existing Secret or write credentials to a Helm-managed manifest.
func ensureProxySecret(ctx context.Context, client kubernetes.Interface, meta metav1.ObjectMeta, httpProxy, httpsProxy string) (*corev1.Secret, error) {
	namespace := meta.Name
	secrets := client.CoreV1().Secrets(namespace)
	secretLabels := kotsadmtypes.GetKotsadmLabels(proxySecretOwnerLabels())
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
				Labels: secretLabels,
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("get SDK proxy Secret: %w", err)
	}
	if secret.Labels[proxySecretLabel] != "true" || secret.Type != corev1.SecretTypeOpaque ||
		(secret.Labels[proxyOwnerLabel] != "" && secret.Labels[proxyOwnerLabel] != util.PodNamespace) {
		return nil, fmt.Errorf("refusing to overwrite unrelated Secret %s/%s", namespace, proxy.SecretName)
	}
	secretLabels = kotsadmtypes.MergeLabels(secret.Labels, secretLabels)
	if maps.Equal(secret.Labels, secretLabels) && maps.EqualFunc(secret.Data, data, bytes.Equal) {
		return secret, nil
	}
	secret.Labels = secretLabels
	secret.Data = data
	return secrets.Update(ctx, secret, metav1.UpdateOptions{})
}

// The post-renderer no longer runs when authentication is removed. Look up
// this KOTS installation's Secrets after the entire deploy succeeds, including
// those in an SDK namespaceOverride outside the Helm release namespace.
func (o *Operator) cleanupProxySecrets(ctx context.Context, appSlug string, previous *kotsutil.KotsKinds) {
	if util.PodNamespace == "" || proxy.HasCredentials(proxyValue("HTTP_PROXY")) || proxy.HasCredentials(proxyValue("HTTPS_PROXY")) {
		return
	}
	scopes := sets.New(metav1.NamespaceAll)
	if !k8sutil.IsKotsadmClusterScoped(ctx, o.k8sClientset, util.PodNamespace) {
		scopes = sets.New(util.AppNamespace(), util.PodNamespace)
		scopes.Insert(previous.KotsApplication.Spec.AdditionalNamespaces...)
		if identitydeploy.IsEnabled(previous.Identity, previous.IdentityConfig) {
			scopes.Insert(identitytypes.Namespace(appSlug))
		}
		scopes.Delete("", "*")
	}
	opts := metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", proxy.SecretName).String(),
		LabelSelector: proxySecretOwnerLabels().AsSelector().String(),
	}
	for ns := range scopes {
		secrets, err := o.k8sClientset.CoreV1().Secrets(ns).List(ctx, opts)
		if err != nil {
			logger.Warnf("Cannot list managed SDK proxy Secrets: %v", err)
			continue
		}
		for i := range secrets.Items {
			secret := &secrets.Items[i]
			if secret.Name != proxy.SecretName || secret.Type != corev1.SecretTypeOpaque {
				continue
			}
			if err := deleteUnusedProxySecret(ctx, o.k8sClientset, secret); err != nil {
				logger.Warnf("Cannot clean up SDK proxy Secret in %s: %v", secret.Namespace, err)
			}
		}
	}
}

func deleteUnusedProxySecret(ctx context.Context, client kubernetes.Interface, secret *corev1.Secret) error {
	// Another release can still need the Secret even if scaled to zero.
	deployments, err := client.AppsV1().Deployments(secret.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range deployments.Items {
		pod := &corev1.Pod{Spec: deployments.Items[i].Spec.Template.Spec}
		inUse := false
		podutil.VisitPodSecretNames(pod, func(name string) bool {
			inUse = inUse || name == secret.Name
			return !inUse
		})
		if inUse {
			return nil
		}
	}
	// Don't delete a Secret rotated or replaced during the consumer check.
	err = client.CoreV1().Secrets(secret.Namespace).Delete(ctx, secret.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
