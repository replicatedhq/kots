package kotsutil

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/pkg/errors"
	embeddedclusterv1beta1 "github.com/replicatedhq/embedded-cluster/kinds/apis/v1beta1"
	"github.com/replicatedhq/kots/pkg/archives"
	"github.com/replicatedhq/kots/pkg/buildversion"
	"github.com/replicatedhq/kots/pkg/crypto"
	registrytypes "github.com/replicatedhq/kots/pkg/docker/registry/types"
	"github.com/replicatedhq/kots/pkg/k8sutil"
	"github.com/replicatedhq/kots/pkg/kurl"
	"github.com/replicatedhq/kots/pkg/logger"
	"github.com/replicatedhq/kots/pkg/util"
	kotsv1beta1 "github.com/replicatedhq/kotskinds/apis/kots/v1beta1"
	kotsv1beta2 "github.com/replicatedhq/kotskinds/apis/kots/v1beta2"
	kotsscheme "github.com/replicatedhq/kotskinds/client/kotsclientset/scheme"
	"github.com/replicatedhq/kotskinds/pkg/helmchart"
	"github.com/replicatedhq/kotskinds/pkg/licensewrapper"
	kurlscheme "github.com/replicatedhq/kurlkinds/client/kurlclientset/scheme"
	kurlv1beta1 "github.com/replicatedhq/kurlkinds/pkg/apis/cluster/v1beta1"
	troubleshootanalyze "github.com/replicatedhq/troubleshoot/pkg/analyze"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	troubleshootscheme "github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
	"github.com/replicatedhq/troubleshoot/pkg/docrewrite"
	troubleshootpreflight "github.com/replicatedhq/troubleshoot/pkg/preflight"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	dockerref "go.podman.io/image/v5/docker/reference"
	"go.yaml.in/yaml/v2"
	kuberneteserrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	serializer "k8s.io/apimachinery/pkg/runtime/serializer/json"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	applicationv1beta1 "sigs.k8s.io/application/api/v1beta1"
)

func init() {
	kotsscheme.AddToScheme(scheme.Scheme)
	troubleshootscheme.AddToScheme(scheme.Scheme)
	velerov1.AddToScheme(scheme.Scheme)
	kurlscheme.AddToScheme(scheme.Scheme)
	applicationv1beta1.AddToScheme(scheme.Scheme)
	embeddedclusterv1beta1.AddToScheme(scheme.Scheme)
}

var (
	BrandingFontFileExtensions = map[string]string{
		".woff":  "woff",
		".woff2": "woff2",
		".ttf":   "truetype",
		".otf":   "opentype",
		".eot":   "embedded-opentype",
		".svg":   "svg",
	}
)

type OverlySimpleGVK struct {
	APIVersion string               `yaml:"apiVersion"`
	Kind       string               `yaml:"kind"`
	Metadata   OverlySimpleMetadata `yaml:"metadata"`
}

type OverlySimpleMetadata struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
}

// KotsKinds are all of the special "client-side" kinds that are packaged in
// an application. These should be pointers because they are all optional.
// But a few are still expected in the code later, so we make them not pointers,
// because other codepaths expect them to be present
type KotsKinds struct {
	KotsApplication   kotsv1beta1.Application
	Application       *applicationv1beta1.Application
	V1Beta1HelmCharts *kotsv1beta1.HelmChartList
	V1Beta2HelmCharts *kotsv1beta2.HelmChartList

	Collector     *troubleshootv1beta2.Collector
	Preflight     *troubleshootv1beta2.Preflight
	Analyzer      *troubleshootv1beta2.Analyzer
	SupportBundle *troubleshootv1beta2.SupportBundle
	Redactor      *troubleshootv1beta2.Redactor
	HostPreflight *troubleshootv1beta2.HostPreflight

	HasUnsupportedTroubleshoot bool

	Config       *kotsv1beta1.Config
	ConfigValues *kotsv1beta1.ConfigValues

	Installation kotsv1beta1.Installation
	License      *licensewrapper.LicenseWrapper // CHANGED: Supports both v1beta1 and v1beta2

	Identity       *kotsv1beta1.Identity
	IdentityConfig *kotsv1beta1.IdentityConfig

	Backup    *velerov1.Backup
	Restore   *velerov1.Restore
	Installer *kurlv1beta1.Installer

	LintConfig *kotsv1beta1.LintConfig

	Terraforms *kotsv1beta1.TerraformList

	EmbeddedClusterConfig *embeddedclusterv1beta1.Config
}

// GetLicenseVersion returns "v1beta1" or "v1beta2" depending on which license is present.
// Returns empty string if no license is present.
func (k *KotsKinds) GetLicenseVersion() string {
	if k.License.IsV2() {
		return "v1beta2"
	}
	if k.License.IsV1() {
		return "v1beta1"
	}
	return ""
}

// HasLicense returns true if a license exists (either v1beta1 or v1beta2).
func (k *KotsKinds) HasLicense() bool {
	return !k.License.IsEmpty()
}

func IsKotsKind(apiVersion string, kind string) bool {
	if apiVersion == "velero.io/v1" && (kind == "Backup" || kind == "Restore") {
		return true
	}
	if apiVersion == "kots.io/v1beta1" {
		return true
	}
	if apiVersion == "kots.io/v1beta2" {
		return true
	}
	if apiVersion == "troubleshoot.sh/v1beta2" || apiVersion == "troubleshoot.sh/v1beta3" {
		return true
	}
	if apiVersion == "troubleshoot.replicated.com/v1beta1" {
		return true
	}
	if apiVersion == "cluster.kurl.sh/v1beta1" {
		return true
	}
	if apiVersion == "kurl.sh/v1beta1" {
		return true
	}
	// In addition to kotskinds, we exclude the embedded cluster configuration.
	if apiVersion == "embeddedcluster.replicated.com/v1beta1" {
		return true
	}
	// In addition to kotskinds, we exclude the application crd for now
	if apiVersion == "app.k8s.io/v1beta1" {
		return true
	}
	return false
}

func (k *KotsKinds) EncryptConfigValues() error {
	if k.ConfigValues == nil || k.Config == nil {
		return nil
	}

	updated := map[string]kotsv1beta1.ConfigValue{}

	for name, configValue := range k.ConfigValues.Spec.Values {
		updated[name] = configValue

		if configValue.ValuePlaintext != "" {
			// ensure it's a password type
			configItemType := ""

			for _, group := range k.Config.Spec.Groups {
				for _, item := range group.Items {
					if item.Name == name {
						configItemType = item.Type
						goto Found
					}
				}
			}
		Found:

			if configItemType == "" {
				return errors.Errorf("Cannot encrypt item %q because item type was not found", name)
			}
			if configItemType != "password" {
				return errors.Errorf("Cannot encrypt item %q because item type was %q (not password)", name, configItemType)
			}

			encrypted := crypto.Encrypt([]byte(configValue.ValuePlaintext))
			encoded := base64.StdEncoding.EncodeToString(encrypted)

			configValue.Value = encoded
			configValue.ValuePlaintext = ""

			updated[name] = configValue
		}
	}

	k.ConfigValues.Spec.Values = updated

	return nil
}

func (k *KotsKinds) DecryptConfigValues() error {
	if k.ConfigValues == nil {
		return nil
	}

	updated := map[string]kotsv1beta1.ConfigValue{}

	for name, configValue := range k.ConfigValues.Spec.Values {
		// config values doesn't know the type..
		// we could look it up in the config
		// or we can just try to decode and decrypt it

		updated[name] = configValue // will be overwritten if we decrypt anything

		if configValue.Value != "" {
			decoded, err := base64.StdEncoding.DecodeString(configValue.Value)
			if err != nil {
				continue
			}
			decrypted, err := crypto.Decrypt(decoded)
			if err != nil {
				continue
			}

			configValue.Value = ""
			configValue.ValuePlaintext = string(decrypted)

			updated[name] = configValue
		}
	}

	k.ConfigValues.Spec.Values = updated

	return nil
}

func (k *KotsKinds) IsMultiNodeEnabled() bool {
	if k == nil || !k.HasLicense() {
		return false
	}
	return k.License.IsEmbeddedClusterMultiNodeEnabled() // Use wrapper method
}

func (k *KotsKinds) IsConfigurable() bool {
	if k == nil || k.Config == nil {
		return false
	}
	return len(k.Config.Spec.Groups) > 0
}

func (k *KotsKinds) HasPreflights() bool {
	return k != nil && (k.HasUnsupportedTroubleshoot || HasRunnablePreflights(k.Preflight))
}

func HasRunnablePreflights(preflight *troubleshootv1beta2.Preflight) bool {
	if preflight == nil {
		return false
	}
	for _, a := range preflight.Spec.Analyzers {
		exclude := troubleshootanalyze.GetExcludeFlag(a).BoolOrDefaultFalse()
		if !exclude {
			return true
		}
	}
	return false
}

func (k *KotsKinds) HasStrictPreflights() (bool, error) {
	if !k.HasPreflights() {
		return false, nil
	}
	strict, err := troubleshootpreflight.HasStrictAnalyzers(k.Preflight)
	if err != nil {
		return false, errors.Wrap(err, "failed to check strict preflights from spec")
	}
	return strict, nil
}

func (o KotsKinds) Marshal(g string, v string, k string) (string, error) {
	s := serializer.NewYAMLSerializer(serializer.DefaultMetaFactory, scheme.Scheme, scheme.Scheme)

	if g == "kots.io" {
		if v == "v1beta1" {
			switch k {
			case "Application":
				var b bytes.Buffer
				if err := s.Encode(&o.KotsApplication, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode kots application")
				}
				return string(b.Bytes()), nil
			case "Installation":
				var b bytes.Buffer
				if err := s.Encode(&o.Installation, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode installation")
				}
				return string(b.Bytes()), nil
			case "License":
				if !o.HasLicense() {
					return "", nil
				}
				// Marshal whichever version is present
				var b bytes.Buffer
				if o.License.IsV1() {
					if err := s.Encode(o.License.V1, &b); err != nil {
						return "", errors.Wrap(err, "failed to encode v1beta1 license")
					}
				} else if o.License.IsV2() {
					if err := s.Encode(o.License.V2, &b); err != nil {
						return "", errors.Wrap(err, "failed to encode v1beta2 license")
					}
				}
				return string(b.Bytes()), nil
			case "Config":
				if o.Config == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Config, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode config")
				}
				return string(b.Bytes()), nil
			case "ConfigValues":
				if o.ConfigValues == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.ConfigValues, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode configvalues")
				}
				return string(b.Bytes()), nil
			case "Identity":
				if o.Identity == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Identity, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode identity")
				}
				return string(b.Bytes()), nil
			case "IdentityConfig":
				if o.IdentityConfig == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.IdentityConfig, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode identityconfig")
				}
				return string(b.Bytes()), nil
			case "TerraformList":
				if o.Terraforms == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Terraforms, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode terraforms")
				}
				return string(b.Bytes()), nil
			case "HelmChartList":
				if o.V1Beta1HelmCharts == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.V1Beta1HelmCharts, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode v1beta1 helmcharts")
				}
				return string(b.Bytes()), nil
			}
		} else if v == "v1beta2" {
			switch k {
			case "License":
				if !o.HasLicense() {
					return "", nil
				}
				// Marshal whichever version is present
				var b bytes.Buffer
				if o.License.IsV2() {
					if err := s.Encode(o.License.V2, &b); err != nil {
						return "", errors.Wrap(err, "failed to encode v1beta2 license")
					}
				} else if o.License.IsV1() {
					// v1beta2 was requested but we have v1beta1 - marshal it anyway
					if err := s.Encode(o.License.V1, &b); err != nil {
						return "", errors.Wrap(err, "failed to encode v1beta1 license as v1beta2")
					}
				}
				return string(b.Bytes()), nil
			case "HelmChartList":
				if o.V1Beta2HelmCharts == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.V1Beta2HelmCharts, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode v1beta2 helmcharts")
				}
				return string(b.Bytes()), nil
			}
		}
	}

	if g == "troubleshoot.replicated.com" || g == "troubleshoot.sh" {
		if v == "v1beta1" || v == "v1beta2" {
			switch k {
			case "Collector":
				collector := o.Collector
				// SupportBundle overwrites Collector if defined
				if o.SupportBundle != nil {
					collector = SupportBundleToCollector(o.SupportBundle)
				}
				if collector == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(collector, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode collector")
				}
				return string(b.Bytes()), nil
			case "Analyzer":
				analyzer := o.Analyzer
				// SupportBundle overwrites Analyzer if defined
				if o.SupportBundle != nil {
					analyzer = SupportBundleToAnalyzer(o.SupportBundle)
				}
				if analyzer == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(analyzer, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode analyzer")
				}
				return string(b.Bytes()), nil
			case "Preflight":
				if o.Preflight == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Preflight, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode preflight")
				}
				return string(b.Bytes()), nil
			case "HostPreflight":
				if o.HostPreflight == nil {
					return "", nil
				}

				var b bytes.Buffer
				if err := s.Encode(o.HostPreflight, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode hostpreflight")
				}
				return string(b.Bytes()), nil
			case "SupportBundle":
				if o.SupportBundle == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.SupportBundle, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode support bundle")
				}
				return string(b.Bytes()), nil
			case "Redactor":
				if o.Redactor == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Redactor, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode redactor")
				}
				return string(b.Bytes()), nil
			}
		}
	}

	if g == "app.k8s.io" {
		if v == "v1beta1" {
			if k == "Application" {
				if o.Application == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Application, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode application")
				}
				return string(b.Bytes()), nil
			}
		}
	}

	if g == "velero.io" {
		if v == "v1" {
			switch k {
			case "Backup":
				if o.Backup == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Backup, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode backup")
				}
				return string(b.Bytes()), nil
			case "Restore":
				if o.Restore == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Restore, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode restore")
				}
				return string(b.Bytes()), nil
			}
		}
	}

	if g == "kurl.sh" || g == "cluster.kurl.sh" {
		if v == "v1beta1" {
			if k == "Installer" {
				if o.Installer == nil {
					return "", nil
				}
				var b bytes.Buffer
				if err := s.Encode(o.Installer, &b); err != nil {
					return "", errors.Wrap(err, "failed to encode installer")
				}
				return string(b.Bytes()), nil
			}
		}
	}

	if g == "embeddedcluster.replicated.com" && v == "v1beta1" && k == "Config" {
		if o.EmbeddedClusterConfig == nil {
			return "", nil
		}
		var b bytes.Buffer
		if err := s.Encode(o.EmbeddedClusterConfig, &b); err != nil {
			return "", errors.Wrap(err, "failed to encode embedded cluster config")
		}
		return string(b.Bytes()), nil
	}

	return "", errors.Errorf("unknown gvk %s/%s, Kind=%s", g, v, k)
}

func (k *KotsKinds) addKotsKinds(content []byte) error {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	// kots kinds could be part of a multi-yaml doc
	docs := util.ConvertToSingleDocs(content)
	for _, doc := range docs {
		if IsV1Beta3TroubleshootDoc(doc) {
			prepared, err := PrepareSupportBundleReferences(doc)
			if err != nil {
				return errors.Wrap(err, "failed to prepare v1beta3 support bundle references")
			}
			doc = prepared
		}
		decoded, gvk, err := decode(doc, nil, nil)
		if IsV1Beta3TroubleshootDoc(doc) || (err == nil && strings.HasPrefix(gvk.String(), "troubleshoot.replicated.com/v1beta1,")) {
			doc, err = docrewrite.ConvertToV1Beta2(doc)
			if err != nil {
				return errors.Wrap(err, "failed to convert to v1beta2")
			}
			decoded, gvk, err = decode(doc, nil, nil)
		}
		if err != nil {
			return errors.Wrapf(err, "failed to decode: %v", string(content))
		}

		switch gvk.String() {
		case "kots.io/v1beta1, Kind=Config":
			k.Config = decoded.(*kotsv1beta1.Config)
		case "kots.io/v1beta1, Kind=ConfigValues":
			k.ConfigValues = decoded.(*kotsv1beta1.ConfigValues)
		case "kots.io/v1beta1, Kind=Application":
			k.KotsApplication = *decoded.(*kotsv1beta1.Application)
		case "kots.io/v1beta1, Kind=License":
			k.License = &licensewrapper.LicenseWrapper{V1: decoded.(*kotsv1beta1.License)}
		case "kots.io/v1beta2, Kind=License":
			k.License = &licensewrapper.LicenseWrapper{V2: decoded.(*kotsv1beta2.License)}
		case "kots.io/v1beta1, Kind=Identity":
			k.Identity = decoded.(*kotsv1beta1.Identity)
		case "kots.io/v1beta1, Kind=IdentityConfig":
			k.IdentityConfig = decoded.(*kotsv1beta1.IdentityConfig)
		case "kots.io/v1beta1, Kind=Installation":
			k.Installation = *decoded.(*kotsv1beta1.Installation)
		case "kots.io/v1beta1, Kind=HelmChart":
			if k.V1Beta1HelmCharts == nil {
				k.V1Beta1HelmCharts = &kotsv1beta1.HelmChartList{
					TypeMeta: metav1.TypeMeta{
						APIVersion: "kots.io/v1beta1",
						Kind:       "HelmChartList",
					},
				}
			}
			k.V1Beta1HelmCharts.Items = append(k.V1Beta1HelmCharts.Items, *decoded.(*kotsv1beta1.HelmChart))
		case "kots.io/v1beta2, Kind=HelmChart":
			if k.V1Beta2HelmCharts == nil {
				k.V1Beta2HelmCharts = &kotsv1beta2.HelmChartList{
					TypeMeta: metav1.TypeMeta{
						APIVersion: "kots.io/v1beta2",
						Kind:       "HelmChartList",
					},
				}
			}
			k.V1Beta2HelmCharts.Items = append(k.V1Beta2HelmCharts.Items, *decoded.(*kotsv1beta2.HelmChart))
		case "kots.io/v1beta1, Kind=LintConfig":
			k.LintConfig = decoded.(*kotsv1beta1.LintConfig)
		case "kots.io/v1beta1, Kind=Terraform":
			if k.Terraforms == nil {
				k.Terraforms = &kotsv1beta1.TerraformList{
					TypeMeta: metav1.TypeMeta{
						APIVersion: "kots.io/v1beta1",
						Kind:       "TerraformList",
					},
				}
			}
			k.Terraforms.Items = append(k.Terraforms.Items, *decoded.(*kotsv1beta1.Terraform))
		case "troubleshoot.sh/v1beta2, Kind=Collector":
			k.Collector = decoded.(*troubleshootv1beta2.Collector)
		case "troubleshoot.sh/v1beta2, Kind=Analyzer":
			k.Analyzer = decoded.(*troubleshootv1beta2.Analyzer)
		case "troubleshoot.sh/v1beta2, Kind=SupportBundle":
			k.SupportBundle = decoded.(*troubleshootv1beta2.SupportBundle)
		case "troubleshoot.sh/v1beta2, Kind=Redactor":
			k.Redactor = decoded.(*troubleshootv1beta2.Redactor)
		case "troubleshoot.sh/v1beta2, Kind=Preflight":
			k.AddPreflight(decoded.(*troubleshootv1beta2.Preflight))
		case "troubleshoot.sh/v1beta2, Kind=HostPreflight":
			k.HostPreflight = decoded.(*troubleshootv1beta2.HostPreflight)
		case "velero.io/v1, Kind=Backup":
			k.Backup = decoded.(*velerov1.Backup)
		case "velero.io/v1, Kind=Restore":
			k.Restore = decoded.(*velerov1.Restore)
		case "kurl.sh/v1beta1, Kind=Installer", "cluster.kurl.sh/v1beta1, Kind=Installer":
			k.Installer = decoded.(*kurlv1beta1.Installer)
		case "app.k8s.io/v1beta1, Kind=Application":
			k.Application = decoded.(*applicationv1beta1.Application)
		case "embeddedcluster.replicated.com/v1beta1, Kind=Config":
			k.EmbeddedClusterConfig = decoded.(*embeddedclusterv1beta1.Config)
		}
	}

	return nil
}

// AddPreflight merges checks while retaining notices independently of order.
func (k *KotsKinds) AddPreflight(preflight *troubleshootv1beta2.Preflight) {
	k.HasUnsupportedTroubleshoot = k.HasUnsupportedTroubleshoot || preflight.Annotations[unsupportedTroubleshootAnnotation] != ""
	// An empty warning marker must not own a supported spec's URI or metadata.
	if k.Preflight != nil && k.Preflight.Annotations[unsupportedTroubleshootAnnotation] != "" && reflect.DeepEqual(k.Preflight.Spec, troubleshootv1beta2.PreflightSpec{}) {
		k.Preflight = nil
	}
	k.Preflight = troubleshootpreflight.ConcatPreflightSpec(k.Preflight, preflight)
	if k.HasUnsupportedTroubleshoot {
		if k.Preflight.Annotations == nil {
			k.Preflight.Annotations = map[string]string{}
		}
		k.Preflight.Annotations[unsupportedTroubleshootAnnotation] = "true"
	}
}

func GetImagesFromKotsKinds(kotsKinds *KotsKinds, destRegistry *registrytypes.RegistryOptions) ([]string, error) {
	if kotsKinds == nil {
		return nil, nil
	}

	allImages := []string{}

	allImages = append(allImages, kotsKinds.KotsApplication.Spec.AdditionalImages...)

	collectors := make([]*troubleshootv1beta2.Collect, 0)
	if kotsKinds.SupportBundle != nil {
		collectors = append(collectors, kotsKinds.SupportBundle.Spec.Collectors...)
	}
	if kotsKinds.Collector != nil {
		collectors = append(collectors, kotsKinds.Collector.Spec.Collectors...)
	}
	if kotsKinds.Preflight != nil {
		collectors = append(collectors, kotsKinds.Preflight.Spec.Collectors...)
	}

	for _, c := range collectors {
		collector := troubleshootv1beta2.GetCollector(c)
		if collector == nil {
			continue
		}

		collectorImages := []string{}
		if imageRunner, ok := collector.(collect.ImageRunner); ok {
			collectorImages = append(collectorImages, imageRunner.GetImage())
		} else if podSpecRunner, ok := collector.(collect.PodSpecRunner); ok {
			podSpec := podSpecRunner.GetPodSpec()
			for _, container := range podSpec.InitContainers {
				collectorImages = append(collectorImages, container.Image)
			}
			for _, container := range podSpec.Containers {
				collectorImages = append(collectorImages, container.Image)
			}
		}

		for _, image := range collectorImages {
			if image == "" {
				continue
			}
			// Images that use templates like LocalImageName should be included in application's additionalImages list.
			// We want the original image names here only, not the templated ones.
			if strings.Contains(image, "repl{{") || strings.Contains(image, "{{repl") {
				continue
			}
			if destRegistry != nil {
				dockerRef, err := dockerref.ParseDockerRef(image)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to parse docker ref %q", image)
				}
				if strings.HasPrefix(destRegistry.Endpoint, dockerref.Domain(dockerRef)) {
					// image points to the destination registry
					continue
				}
			}
			allImages = append(allImages, image)
		}
	}

	return allImages, nil
}

// create a new kots kinds, ensuring that the require objets exist as empty defaults
func EmptyKotsKinds() KotsKinds {
	kotsKinds := KotsKinds{
		Installation: kotsv1beta1.Installation{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "kots.io/v1beta1",
				Kind:       "Installation",
			},
		},
		KotsApplication: kotsv1beta1.Application{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "kots.io/v1beta1",
				Kind:       "Application",
			},
		},
	}

	return kotsKinds
}

// GetKotsKindsPath returns the path to load kots kinds from in an app version archive created by kots
func GetKotsKindsPath(archive string) string {
	if archive == "" {
		return ""
	}

	kotsKindsPath := archive
	if _, err := os.Stat(filepath.Join(archive, "kotsKinds")); err == nil {
		// contains the rendered kots kinds if exists, prioritize it over upstream. only newer versions of kots create this directory.
		kotsKindsPath = filepath.Join(archive, "kotsKinds")
	} else if _, err := os.Stat(filepath.Join(archive, "upstream")); err == nil {
		// contains the non-rendered kots kinds, fallback to it if kotsKinds directory doesn't exist. this directory should always exist.
		kotsKindsPath = filepath.Join(archive, "upstream")
	}

	return kotsKindsPath
}

// LoadKotsKinds loads kots kinds from an app version archive created by kots.
// it loads the rendered kots kinds if they exist (should always be the case for app version archives created by newer kots versions).
// otherwise it loads the non-rendered kots kinds (app version archives created by older kots versions).
func LoadKotsKinds(archive string) (*KotsKinds, error) {
	return LoadKotsKindsWithOpts(archive, LoadKotsKindsOptions{Strict: true})
}

// When strict is true, it returns an error if it fails to load any kotskinds file.
// When strict is false, kotskinds with errors will be ignored if they cannot be parsed.
type LoadKotsKindsOptions struct {
	Strict bool
}

func LoadKotsKindsWithOpts(archive string, opts LoadKotsKindsOptions) (*KotsKinds, error) {
	kotsKinds := EmptyKotsKinds()

	fromDir := GetKotsKindsPath(archive)
	if fromDir == "" {
		return &kotsKinds, nil
	}

	err := filepath.Walk(fromDir,
		func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if info.IsDir() {
				return nil
			}

			contents, err := os.ReadFile(path)
			if err != nil {
				return errors.Wrapf(err, "failed to read file %s", path)
			}

			o := OverlySimpleGVK{}

			if err := yaml.Unmarshal(contents, &o); err != nil {
				// can't parse as a simple GVK, most probably not a yaml file. log an error based on extension and continue
				if ext := filepath.Ext(path); ext == ".yaml" || ext == ".yml" {
					logger.Errorf("Failed to parse yaml file %s: %v", path, err)
				}
				return nil
			}

			if !IsKotsKind(o.APIVersion, o.Kind) {
				return nil
			}

			if err := kotsKinds.addKotsKinds(contents); err != nil {
				if opts.Strict {
					return errors.Wrapf(err, "failed to add kots kinds from %s", path)
				}
			}

			return nil
		})
	if err != nil {
		return nil, errors.Wrap(err, "failed to walk upstream dir")
	}

	return &kotsKinds, nil
}

func KotsKindsFromMap(kotsKindsMap map[string][]byte) (*KotsKinds, error) {
	kotsKinds := EmptyKotsKinds()

	for path, content := range kotsKindsMap {
		if err := kotsKinds.addKotsKinds(content); err != nil {
			return nil, errors.Wrapf(err, "failed to parse kots kind %s", path)
		}
	}

	return &kotsKinds, nil
}

func WriteKotsKinds(kotsKinds map[string][]byte, rootDir string) error {
	// Remove any existing files from previous renders.
	_, err := os.Stat(rootDir)
	if err == nil {
		if err := os.RemoveAll(rootDir); err != nil {
			return errors.Wrap(err, "failed to remove previous content in base")
		}
	}

	if err := os.MkdirAll(rootDir, 0744); err != nil {
		return errors.Wrap(err, "failed to mkdir for base root")
	}

	for filePath, content := range kotsKinds {
		fileRenderPath := filepath.Join(rootDir, filePath)
		d, _ := path.Split(fileRenderPath)
		if _, err := os.Stat(d); os.IsNotExist(err) {
			if err := os.MkdirAll(d, 0755); err != nil {
				return errors.Wrapf(err, "failed to mkdir %s", d)
			}
		}

		if err := os.WriteFile(fileRenderPath, content, 0644); err != nil {
			return errors.Wrap(err, "failed to write base file")
		}
	}

	return nil
}

func loadRuntimeObjectsFromPath(apiVersion, kind, fromDir string) ([]runtime.Object, error) {
	objects := []runtime.Object{}
	decode := scheme.Codecs.UniversalDeserializer().Decode
	err := filepath.Walk(fromDir,
		func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if info.IsDir() {
				return nil
			}

			contents, err := os.ReadFile(path)
			if err != nil {
				return errors.Wrap(err, "failed to read file")
			}

			if !IsApiVersionKind(contents, apiVersion, kind) {
				return nil
			}

			decoded, gvk, err := decode(contents, nil, nil)
			if err != nil {
				return errors.Wrapf(err, "failed to decode: %v", string(contents))
			}

			if gvk.String() == fmt.Sprintf("%s, Kind=%s", apiVersion, kind) {
				objects = append(objects, decoded)
			}

			return nil
		})
	if err != nil {
		if !strings.Contains(err.Error(), "no such file or directory") {
			return nil, errors.Wrap(err, "failed to walk upstream dir")
		}
	}

	return objects, nil
}

func IsApiVersionKind(content []byte, apiVersion, kind string) bool {
	gvk := OverlySimpleGVK{}
	if err := yaml.Unmarshal(content, &gvk); err != nil {
		return false
	}
	if gvk.APIVersion == apiVersion && gvk.Kind == kind {
		return true
	}
	return false
}

func LoadInstallationFromPath(installationFilePath string) (*kotsv1beta1.Installation, error) {
	installationData, err := os.ReadFile(installationFilePath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read installation file")
	}

	return LoadInstallationFromContents(installationData)
}

func LoadSupportBundleFromContents(data []byte) (*troubleshootv1beta2.SupportBundle, error) {
	if IsV1Beta3TroubleshootDoc(data) {
		converted, err := PrepareSupportBundleReferences(data)
		if err != nil {
			return nil, errors.Wrap(err, "failed to prepare v1beta3 support bundle")
		}
		data = converted
	}
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(data), nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(data))
	}

	if gvk.Group != "troubleshoot.sh" || gvk.Version != "v1beta2" || gvk.Kind != "SupportBundle" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*troubleshootv1beta2.SupportBundle), nil
}

func FindKotsAppInPath(fromDir string) (*kotsv1beta1.Application, error) {
	objects, err := loadRuntimeObjectsFromPath("kots.io/v1beta1", "Application", fromDir)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to load v1beta2 HelmCharts from %s", fromDir)
	}

	if len(objects) == 0 {
		return nil, nil
	}

	// we only support having one kots app spec
	return objects[0].(*kotsv1beta1.Application), nil
}

func LoadKotsAppFromContents(data []byte) (*kotsv1beta1.Application, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(data), nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(data))
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "Application" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.Application), nil
}

func LoadV1Beta1HelmChartListFromContents(data []byte) (*kotsv1beta1.HelmChartList, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode(data, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(data))
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "HelmChartList" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.HelmChartList), nil
}

func LoadV1Beta1HelmChartFromContents(content []byte) (*kotsv1beta1.HelmChart, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "HelmChart" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.HelmChart), nil
}

func LoadV1Beta2HelmChartFromContents(content []byte) (*kotsv1beta2.HelmChart, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta2" || gvk.Kind != "HelmChart" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta2.HelmChart), nil
}

func LoadInstallationFromContents(installationData []byte) (*kotsv1beta1.Installation, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(installationData), nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(installationData))
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "Installation" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.Installation), nil
}

// LoadLicenseFromPath deserializes a KOTS License file from a specified path.
// Deprecated: Use github.com/replicatedhq/kotskinds/pkg/licensewrapper.LoadLicenseFromPath directly.
// This function only returns v1beta1 licenses for backward compatibility. For v1beta2 support, use the wrapper.
func LoadLicenseFromPath(licenseFilePath string) (*kotsv1beta1.License, error) {
	licenseData, err := os.ReadFile(licenseFilePath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read license file")
	}

	return LoadLicenseFromBytes(licenseData)
}

// LoadLicenseFromBytes deserializes a KOTS License from bytes.
// Deprecated: Use github.com/replicatedhq/kotskinds/pkg/licensewrapper.LoadLicenseFromBytes directly.
// This function only returns v1beta1 licenses for backward compatibility. For v1beta2 support, use the wrapper.
func LoadLicenseFromBytes(data []byte) (*kotsv1beta1.License, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(data), nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode license data")
	}

	if gvk.Group != "kots.io" || gvk.Kind != "License" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	// Only return v1beta1 for backward compatibility
	if gvk.Version != "v1beta1" {
		return nil, errors.Errorf("expected v1beta1 license, got %s (use licensewrapper for multi-version support)", gvk.Version)
	}

	return obj.(*kotsv1beta1.License), nil
}

func LoadEmbeddedClusterConfigFromBytes(data []byte) (*embeddedclusterv1beta1.Config, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(data), nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(data))
	}
	if gvk.Group != "embeddedcluster.replicated.com" || gvk.Version != "v1beta1" || gvk.Kind != "Config" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}
	return obj.(*embeddedclusterv1beta1.Config), nil
}

func LoadConfigValuesFromFile(configValuesFilePath string) (*kotsv1beta1.ConfigValues, error) {
	configValuesData, err := os.ReadFile(configValuesFilePath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read configvalues file")
	}

	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(configValuesData), nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode configvalues data")
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "ConfigValues" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.ConfigValues), nil
}

func FindConfigInPath(fromDir string) (*kotsv1beta1.Config, error) {
	objects, err := loadRuntimeObjectsFromPath("kots.io/v1beta1", "Config", fromDir)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to load Config from %s", fromDir)
	}

	if len(objects) == 0 {
		return nil, nil
	}

	// we only support having one config spec
	return objects[0].(*kotsv1beta1.Config), nil
}

func LoadConfigFromBytes(data []byte) (*kotsv1beta1.Config, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode(data, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode config data")
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "Config" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.Config), nil
}

func LoadConfigValuesFromBytes(data []byte) (*kotsv1beta1.ConfigValues, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode(data, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode config data")
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "ConfigValues" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.ConfigValues), nil
}

func LoadPreflightFromContents(content []byte) (*troubleshootv1beta2.Preflight, error) {
	content, err := PrepareSupportBundleReferences(content)
	if err != nil {
		return nil, errors.Wrap(err, "failed to prepare preflight references")
	}
	content, err = docrewrite.ConvertToV1Beta2(content)
	if err != nil {
		return nil, errors.Wrap(err, "failed to convert to v1beta2")
	}

	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "not a preflight")
	}

	if gvk.String() == "troubleshoot.sh/v1beta2, Kind=Preflight" {
		return obj.(*troubleshootv1beta2.Preflight), nil
	}

	if gvk.String() == "troubleshoot.replicated.com/v1beta1, Kind=Preflight" {
		return obj.(*troubleshootv1beta2.Preflight), nil
	}

	return nil, errors.Errorf("not a preflight: %s", gvk.String())

}

func LoadBackupFromContents(content []byte) (*velerov1.Backup, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.String() != "velero.io/v1, Kind=Backup" {
		return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
	}

	return obj.(*velerov1.Backup), nil
}

func LoadRestoreFromContents(content []byte) (*velerov1.Restore, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.String() != "velero.io/v1, Kind=Restore" {
		return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
	}

	return obj.(*velerov1.Restore), nil
}

func LoadApplicationFromContents(content []byte) (*applicationv1beta1.Application, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.String() != "app.k8s.io/v1beta1, Kind=Application" {
		return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
	}

	return obj.(*applicationv1beta1.Application), nil
}

func LoadApplicationFromBytes(content []byte) (*kotsv1beta1.Application, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to decode: %v", string(content))
	}

	if gvk.String() != "kots.io/v1beta1, Kind=Application" {
		return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.Application), nil
}

func SupportBundleToCollector(sb *troubleshootv1beta2.SupportBundle) *troubleshootv1beta2.Collector {
	return &troubleshootv1beta2.Collector{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "troubleshoot.sh/v1beta2",
			Kind:       "Collector",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-collector", sb.Name),
		},
		Spec: troubleshootv1beta2.CollectorSpec{
			Collectors: sb.Spec.Collectors,
		},
	}
}

func SupportBundleToAnalyzer(sb *troubleshootv1beta2.SupportBundle) *troubleshootv1beta2.Analyzer {
	return &troubleshootv1beta2.Analyzer{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "troubleshoot.sh/v1beta2",
			Kind:       "Analyzer",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-analyzer", sb.Name),
		},
		Spec: troubleshootv1beta2.AnalyzerSpec{
			Analyzers: sb.Spec.Analyzers,
		},
	}
}

type InstallationParams struct {
	KotsadmRegistry        string
	SkipImagePush          bool
	SkipPreflights         bool
	SkipCompatibilityCheck bool
	RegistryIsReadOnly     bool
	EnableImageDeletion    bool
	EnsureRBAC             bool
	SkipRBACCheck          bool
	UseMinimalRBAC         bool
	StrictSecurityContext  bool
	WaitDuration           time.Duration
	WithMinio              bool
	AppVersionLabel        string
	RequestedChannelSlug   string
	AdditionalAnnotations  map[string]string
	AdditionalLabels       map[string]string

	// Prune is an operator-controlled escape hatch (set directly on the kotsadm-confg
	// ConfigMap) for cleaning up old support bundle and app version archives.
	PruneEnabled            bool
	PruneSupportBundleCount int // Max support bundle archives retained per app
	PruneAppVersionCount    int // Max app version archives retained per app
}

const (
	defaultPruneSupportBundleCount = 25
	defaultPruneAppVersionCount    = 50
)

func GetInstallationParams(configMapName string) (InstallationParams, error) {
	autoConfig := InstallationParams{}

	clientset, err := k8sutil.GetClientset()
	if err != nil {
		return autoConfig, errors.Wrap(err, "failed to get k8s clientset")
	}

	return GetInstallationParamsWithClientset(clientset, configMapName, util.PodNamespace)
}

func GetInstallationParamsWithClientset(clientset kubernetes.Interface, configMapName string, namespace string) (InstallationParams, error) {
	autoConfig := InstallationParams{
		PruneSupportBundleCount: defaultPruneSupportBundleCount,
		PruneAppVersionCount:    defaultPruneAppVersionCount,
	}

	isKurl, err := kurl.IsKurl(clientset)
	if err != nil {
		return autoConfig, errors.Wrap(err, "failed to check if cluster is kurl")
	}

	kotsadmConfigMap, err := clientset.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
	if err != nil {
		if kuberneteserrors.IsNotFound(err) {
			return autoConfig, nil
		}
		return autoConfig, errors.Wrap(err, "failed to get existing kotsadm config map")
	}

	autoConfig.KotsadmRegistry = kotsadmConfigMap.Data["kotsadm-registry"]
	autoConfig.SkipImagePush, _ = strconv.ParseBool(kotsadmConfigMap.Data["initial-app-images-pushed"])
	autoConfig.SkipPreflights, _ = strconv.ParseBool(kotsadmConfigMap.Data["skip-preflights"])
	autoConfig.SkipCompatibilityCheck, _ = strconv.ParseBool(kotsadmConfigMap.Data["skip-compatibility-check"])
	autoConfig.RegistryIsReadOnly, _ = strconv.ParseBool(kotsadmConfigMap.Data["registry-is-read-only"])
	autoConfig.EnsureRBAC, _ = strconv.ParseBool(kotsadmConfigMap.Data["ensure-rbac"])
	autoConfig.SkipRBACCheck, _ = strconv.ParseBool(kotsadmConfigMap.Data["skip-rbac-check"])
	autoConfig.UseMinimalRBAC, _ = strconv.ParseBool(kotsadmConfigMap.Data["use-minimal-rbac"])
	autoConfig.StrictSecurityContext, _ = strconv.ParseBool(kotsadmConfigMap.Data["strict-security-context"])
	autoConfig.WaitDuration, _ = time.ParseDuration(kotsadmConfigMap.Data["wait-duration"])
	autoConfig.WithMinio, _ = strconv.ParseBool(kotsadmConfigMap.Data["with-minio"])
	autoConfig.AppVersionLabel = kotsadmConfigMap.Data["app-version-label"]
	autoConfig.RequestedChannelSlug = kotsadmConfigMap.Data["requested-channel-slug"]

	autoConfig.PruneEnabled, _ = strconv.ParseBool(kotsadmConfigMap.Data["prune-enabled"])
	if v, ok := kotsadmConfigMap.Data["prune-support-bundle-count"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			autoConfig.PruneSupportBundleCount = n
		} else {
			logger.Warnf("invalid prune-support-bundle-count %q in kotsadm config map, ignoring", v)
		}
	}
	if v, ok := kotsadmConfigMap.Data["prune-app-version-count"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			autoConfig.PruneAppVersionCount = n
		} else {
			logger.Warnf("invalid prune-app-version-count %q in kotsadm config map, ignoring", v)
		}
	}

	if enableImageDeletion, ok := kotsadmConfigMap.Data["enable-image-deletion"]; ok {
		autoConfig.EnableImageDeletion, _ = strconv.ParseBool(enableImageDeletion)
	} else {
		autoConfig.EnableImageDeletion = isKurl
	}

	autoConfig.AdditionalAnnotations = make(map[string]string)
	allAnnotations := strings.Split(kotsadmConfigMap.Data["additional-annotations"], ",")
	for _, annotation := range allAnnotations {
		if annotation == "" {
			continue
		}
		parts := strings.Split(annotation, "=")
		if len(parts) != 2 {
			return autoConfig, errors.Errorf("invalid additional annotation %q", annotation)
		}
		autoConfig.AdditionalAnnotations[parts[0]] = parts[1]
	}
	autoConfig.AdditionalLabels = make(map[string]string)
	allLabels := strings.Split(kotsadmConfigMap.Data["additional-labels"], ",")
	for _, label := range allLabels {
		if label == "" {
			continue
		}
		parts := strings.Split(label, "=")
		if len(parts) != 2 {
			return autoConfig, errors.Errorf("invalid additional label %q", label)
		}
		autoConfig.AdditionalLabels[parts[0]] = parts[1]
	}

	return autoConfig, nil
}

func LoadIngressConfigFromContents(content []byte) (*kotsv1beta1.IngressConfig, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode content")
	}

	if gvk.Group == "kots.io" && gvk.Version == "v1beta1" && gvk.Kind == "IngressConfig" {
		return obj.(*kotsv1beta1.IngressConfig), nil
	}

	return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
}

func LoadIdentityFromContents(content []byte) (*kotsv1beta1.Identity, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode content")
	}

	if gvk.Group == "kots.io" && gvk.Version == "v1beta1" && gvk.Kind == "Identity" {
		return obj.(*kotsv1beta1.Identity), nil
	}

	return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
}

func LoadIdentityConfigFromContents(content []byte) (*kotsv1beta1.IdentityConfig, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode

	obj, gvk, err := decode(content, nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode content")
	}

	if gvk.Group == "kots.io" && gvk.Version == "v1beta1" && gvk.Kind == "IdentityConfig" {
		return obj.(*kotsv1beta1.IdentityConfig), nil
	}

	return nil, errors.Errorf("unexpected gvk: %s", gvk.String())
}

func EncodeIngressConfig(ingressConfig kotsv1beta1.IngressConfig) ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	s := serializer.NewYAMLSerializer(serializer.DefaultMetaFactory, scheme.Scheme, scheme.Scheme)
	err := s.Encode(&ingressConfig, buf)
	return buf.Bytes(), err
}

func EncodeIdentityConfig(spec kotsv1beta1.IdentityConfig) ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	s := serializer.NewYAMLSerializer(serializer.DefaultMetaFactory, scheme.Scheme, scheme.Scheme)
	err := s.Encode(&spec, buf)
	return buf.Bytes(), err
}

func IsKotsVersionCompatibleWithApp(kotsApplication kotsv1beta1.Application, isInstall bool) bool {
	actualSemver, err := semver.ParseTolerant(buildversion.Version())
	if err != nil {
		return true
	}

	if kotsApplication.Spec.MinKotsVersion != "" {
		minSemver, err := semver.ParseTolerant(kotsApplication.Spec.MinKotsVersion)
		if err != nil {
			logger.Error(errors.Wrap(err, "minimum kots version specified in the application spec is invalid"))
		} else if actualSemver.LT(minSemver) {
			return false
		}
	}

	if isInstall && kotsApplication.Spec.TargetKotsVersion != "" {
		targetSemver, err := semver.ParseTolerant(kotsApplication.Spec.TargetKotsVersion)
		if err != nil {
			logger.Error(errors.Wrap(err, "target kots version specified in the application spec is invalid"))
		} else if actualSemver.GT(targetSemver) {
			return false
		}
	}

	return true
}

func GetIncompatbileKotsVersionMessage(kotsApplication kotsv1beta1.Application, isInstall bool) string {
	appName := kotsApplication.Spec.Title
	if appName == "" {
		appName = "the app"
	}

	desiredKotsVersion := kotsApplication.Spec.TargetKotsVersion
	if desiredKotsVersion == "" {
		desiredKotsVersion = kotsApplication.Spec.MinKotsVersion
	}

	if isInstall {
		return fmt.Sprintf(
			"This version of %s requires a different version of KOTS from what you currently have installed.\nInstall KOTS version %s and try again.",
			appName,
			desiredKotsVersion,
		)
	}

	return fmt.Sprintf(
		"This version of %s requires a version of KOTS that is different than what you currently have installed. Upgrade KOTS to version %s, and then download this application version again in the admin console or with the 'kots upstream download' command.",
		appName,
		desiredKotsVersion,
	)
}

func IsKotsAutoUpgradeSupported(app *kotsv1beta1.Application) bool {
	if app == nil {
		return false
	}

	for _, f := range app.Spec.ConsoleFeatureFlags {
		if f == "admin-console-auto-updates" {
			return true
		}
	}

	return false
}

func RemoveAppVersionLabelFromInstallationParams(configMapName string) error {
	clientset, err := k8sutil.GetClientset()
	if err != nil {
		return errors.Wrap(err, "failed to get k8s clientset")
	}

	kotsadmConfigMap, err := clientset.CoreV1().ConfigMaps(util.PodNamespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
	if err != nil {
		if kuberneteserrors.IsNotFound(err) {
			return nil
		}
		return errors.Wrap(err, "failed to get existing kotsadm config map")
	}

	if kotsadmConfigMap.Data["app-version-label"] == "" {
		return nil
	}

	delete(kotsadmConfigMap.Data, "app-version-label")

	_, err = clientset.CoreV1().ConfigMaps(util.PodNamespace).Update(context.TODO(), kotsadmConfigMap, metav1.UpdateOptions{})
	if err != nil {
		return errors.Wrap(err, "failed to update kotsadm config map")
	}

	return nil
}

func FindAirgapMetaInDir(root string) (*kotsv1beta1.Airgap, error) {
	files, err := os.ReadDir(root)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read airgap directory content")
	}

	for _, file := range files {
		if file.IsDir() {
			continue
		}

		contents, err := os.ReadFile(filepath.Join(root, file.Name()))
		if err != nil {
			// TODO: log?
			continue
		}

		airgap, err := LoadAirgapFromBytes(contents)
		if err != nil {
			// TODO: log?
			continue
		}

		return airgap, nil
	}

	return nil, errors.Errorf("airgap meta not found in %s", root)
}

func FindAirgapMetaInBundle(airgapBundle string) (*kotsv1beta1.Airgap, error) {
	content, err := archives.GetFileContentFromTGZArchive("airgap.yaml", airgapBundle)
	if err != nil {
		return nil, errors.Wrap(err, "failed to extract airgap.yaml file")
	}
	return LoadAirgapFromBytes(content)
}

func LoadAirgapFromBytes(data []byte) (*kotsv1beta1.Airgap, error) {
	decode := scheme.Codecs.UniversalDeserializer().Decode
	obj, gvk, err := decode([]byte(data), nil, nil)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode airgap data")
	}

	if gvk.Group != "kots.io" || gvk.Version != "v1beta1" || gvk.Kind != "Airgap" {
		return nil, errors.Errorf("unexpected GVK: %s", gvk.String())
	}

	return obj.(*kotsv1beta1.Airgap), nil
}

func GetKOTSBinPath() string {
	if util.PodNamespace != "" {
		// check that we are inside a kubernetes pod
		//nolint:gosec // G101: This is a standard Kubernetes service account token path, not a hardcoded credential
		tokenFile := "/var/run/secrets/kubernetes.io/serviceaccount/token"
		if _, err := os.Stat(tokenFile); err == nil {
			// we're inside the kotsadm pod, the kots binary exists at /kots
			return "/kots"
		}
	}

	// we're not inside the kotsadm pod, return the command used to run kots
	return os.Args[0]
}

func LoadBrandingArchiveFromPath(archivePath string) (*bytes.Buffer, error) {
	fileInfo, err := os.Stat(archivePath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to stat branding archive path")
	}
	if !fileInfo.IsDir() {
		return nil, errors.New("branding archive path is not a directory")
	}

	buf := bytes.NewBuffer(nil)
	gz := gzip.NewWriter(buf)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	hasFiles := false

	err = filepath.Walk(archivePath,
		func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if info.IsDir() {
				return nil
			}

			ext := filepath.Ext(path)
			_, isFontFile := BrandingFontFileExtensions[ext]
			if ext != ".yaml" && ext != ".css" && !isFontFile {
				return nil
			}

			contents, err := os.ReadFile(path)
			if err != nil {
				return errors.Wrap(err, "failed to read file")
			}

			name := strings.TrimPrefix(path, archivePath+string(os.PathSeparator))

			if ext == ".yaml" {
				_, gvk, err := scheme.Codecs.UniversalDeserializer().Decode(contents, nil, nil)
				if err != nil {
					return nil
				}

				if gvk.String() != "kots.io/v1beta1, Kind=Application" {
					return nil
				}

				name = "application.yaml"
			}

			hdr := &tar.Header{
				Name:    name,
				Mode:    int64(info.Mode()),
				Size:    info.Size(),
				ModTime: info.ModTime(),
			}

			if err := tw.WriteHeader(hdr); err != nil {
				return errors.Wrap(err, "failed to write tar header")
			}

			if _, err := tw.Write(contents); err != nil {
				return errors.Wrap(err, "failed to write tar contents")
			}

			hasFiles = true

			return nil
		})
	if err != nil {
		return nil, errors.Wrap(err, "failed to walk archive path")
	}

	if !hasFiles {
		return bytes.NewBuffer(nil), nil
	}

	return buf, nil
}

// FilterV1Beta1ChartsWithV1Beta2Charts filters out any v1beta1 charts where a cooresponding v1beta2 chart exists with the same release name
// (or chart name if release name is not set)
func FilterV1Beta1ChartsWithV1Beta2Charts(v1Beta1Charts []kotsv1beta1.HelmChart, v1Beta2Charts []kotsv1beta2.HelmChart) []kotsv1beta1.HelmChart {
	v1Beta2ChartMap := map[string]bool{}
	for _, v1beta2Chart := range v1Beta2Charts {
		v1Beta2ChartMap[v1beta2Chart.GetReleaseName()] = true
	}

	filteredCharts := []kotsv1beta1.HelmChart{}
	for _, chart := range v1Beta1Charts {
		if v1Beta2ChartMap[chart.GetReleaseName()] {
			continue
		}
		filteredCharts = append(filteredCharts, chart)
	}

	return filteredCharts
}

// HelmChartValues applies values and optionalValues without mutating the chart.
func HelmChartValues(chart helmchart.HelmChartInterface) (map[string]interface{}, error) {
	data, err := json.Marshal(chart)
	if err != nil {
		return nil, errors.Wrap(err, "failed to marshal HelmChart for value normalization")
	}
	var normalized kotsv1beta2.HelmChart
	if err := json.Unmarshal(data, &normalized); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal normalized HelmChart")
	}
	merged := normalized.Spec.Values
	if merged == nil {
		merged = map[string]kotsv1beta2.MappedChartValue{}
	}
	for _, optional := range normalized.Spec.OptionalValues {
		enabled, err := strconv.ParseBool(optional.When)
		if err != nil {
			return nil, errors.Wrap(err, "failed to parse when conditional on optional values")
		}
		if !enabled {
			continue
		}
		if optional.RecursiveMerge {
			merged = kotsv1beta2.MergeHelmChartValues(merged, optional.Values)
		} else {
			maps.Copy(merged, optional.Values)
		}
	}
	return normalized.Spec.GetHelmValues(merged)
}

func MustMarshalInstallation(installation *kotsv1beta1.Installation) []byte {
	b, err := MarshalRuntimeObject(installation)
	if err != nil {
		panic(err)
	}
	return b
}

func MarshalRuntimeObject(obj runtime.Object) ([]byte, error) {
	s := serializer.NewYAMLSerializer(serializer.DefaultMetaFactory, scheme.Scheme, scheme.Scheme)

	var b bytes.Buffer
	if err := s.Encode(obj, &b); err != nil {
		return nil, errors.Wrap(err, "failed to encode object")
	}

	return b.Bytes(), nil
}

// this is here to avoid a circular dependency
func SaveInstallation(installation *kotsv1beta1.Installation, upstreamDir string) error {
	filename := path.Join(upstreamDir, "userdata", "installation.yaml")
	err := os.WriteFile(filename, MustMarshalInstallation(installation), 0644)
	if err != nil {
		return errors.Wrap(err, "failed to write installation")
	}
	return nil
}

func GetKOTSBinFromAirgapBundle(airgapBundle string) (string, error) {
	airgap, err := FindAirgapMetaInBundle(airgapBundle)
	if err != nil {
		return "", errors.Wrap(err, "failed to find airgap meta in bundle")
	}
	if airgap.Spec.EmbeddedClusterArtifacts == nil {
		return "", errors.New("airgap bundle does not contain embedded cluster artifacts")
	}
	if airgap.Spec.EmbeddedClusterArtifacts.AdditionalArtifacts == nil {
		return "", errors.New("airgap bundle does not contain additional embedded cluster artifacts")
	}

	location, ok := airgap.Spec.EmbeddedClusterArtifacts.AdditionalArtifacts["kots"]
	if !ok {
		return "", errors.New("airgap bundle does not contain kots binary")
	}

	kotsTGZ, err := archives.GetFileFromTGZArchive(location, airgapBundle)
	if err != nil {
		return "", errors.Wrap(err, "failed to get kots tarball from airgap bundle")
	}
	defer os.Remove(kotsTGZ)

	kotsBin, err := archives.GetFileFromTGZArchive("kots", kotsTGZ)
	if err != nil {
		return "", errors.Wrap(err, "failed to get kots binary from kots tarball")
	}
	if err := os.Chmod(kotsBin, 0755); err != nil {
		return "", errors.Wrap(err, "failed to chmod kots binary")
	}
	return kotsBin, nil
}

func GetECVersionFromAirgapBundle(airgapBundle string) (string, error) {
	airgap, err := FindAirgapMetaInBundle(airgapBundle)
	if err != nil {
		return "", errors.Wrap(err, "failed to find airgap meta in bundle")
	}
	if airgap.Spec.EmbeddedClusterArtifacts == nil {
		return "", errors.New("airgap bundle does not contain embedded cluster artifacts")
	}
	if airgap.Spec.EmbeddedClusterArtifacts.Metadata == "" {
		return "", errors.New("airgap bundle does not contain metadata")
	}

	metadataContent, err := archives.GetFileContentFromTGZArchive(airgap.Spec.EmbeddedClusterArtifacts.Metadata, airgapBundle)
	if err != nil {
		return "", errors.Wrap(err, "failed to get embedded cluster metadata from airgap bundle")
	}

	// use minimal/generic struct to avoid schema mismatches
	type ecMetadata struct {
		Versions map[string]string
	}
	var meta ecMetadata
	if err := json.Unmarshal(metadataContent, &meta); err != nil {
		return "", errors.Wrap(err, "failed to unmarshal embedded cluster metadata")
	}
	if meta.Versions == nil {
		return "", errors.New("versions not found in embedded cluster metadata")
	}

	ecVersion, ok := meta.Versions["Installer"]
	if !ok {
		return "", errors.New("installer version not found in embedded cluster metadata")
	}
	return ecVersion, nil
}

func FindChannelIDInLicense(requestedSlug string, license *licensewrapper.LicenseWrapper) (string, error) {
	// Add validation at start
	if license.IsEmpty() {
		return "", errors.New("invalid license: must be v1beta1 or v1beta2")
	}

	matchedChannelID := ""
	if requestedSlug != "" {
		// if we do not have a Channels array or its empty, default to using the top level fields for backwards compatibility
		channels := license.GetChannels()
		if len(channels) == 0 {
			logger.Debug("not a multi-channel license, using top level license channel id")
			matchedChannelID = license.GetChannelID()
		} else {
			for _, channel := range channels {
				if channel.ChannelSlug == requestedSlug {
					matchedChannelID = channel.ChannelID
					break
				}
			}
			if matchedChannelID == "" {
				return "", fmt.Errorf("requested install channel slug %q not found in license channels", requestedSlug)
			}
		}
	} else { // this is an install from before the channel slug was added to the configmap
		logger.Debug("requested channel slug not found in configmap, using top level channel id from license")
		matchedChannelID = license.GetChannelID()
	}
	return matchedChannelID, nil
}

func FindChannelInLicense(channelID string, license *licensewrapper.LicenseWrapper) (*kotsv1beta1.Channel, error) {
	if channelID == "" {
		return nil, errors.New("channelID is required")
	}
	if license.IsEmpty() {
		return nil, errors.New("invalid license: must be v1beta1 or v1beta2")
	}

	channels := license.GetChannels()
	if len(channels) == 0 {
		if license.GetChannelID() != channelID {
			return nil, errors.New("channel not found in non-multi channel license")
		}
		// this is an install from before multi channel support, so emulate it using the top level info
		return &kotsv1beta1.Channel{
			ChannelID:        license.GetChannelID(),
			ChannelName:      license.GetChannelName(),
			IsDefault:        true,
			IsSemverRequired: license.IsSemverRequired(),
		}, nil
	}

	for _, channel := range channels {
		if channel.ChannelID == channelID {
			return &channel, nil
		}
	}

	logger.Warnf("channel id '%s' not found in multi channel license with sequence %d", channelID, license.GetLicenseSequence())
	return nil, errors.New("channel not found in multi channel format license")
}

func GetDefaultChannelIDFromLicense(license *licensewrapper.LicenseWrapper) string {
	for _, channel := range license.GetChannels() {
		if channel.IsDefault {
			return channel.ChannelID
		}
	}
	// either this isn't a multi channel license or the default channel is not set
	// either way we should fall back to the top level channel id for backwards compatibility
	return license.GetChannelID()
}
