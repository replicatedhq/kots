package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	operatortypes "github.com/replicatedhq/kots/pkg/operator/types"
	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/util"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// v1beta1 charts already contain the rendered Deployments.
func renderedChartUsesProxy(dir string) (bool, error) {
	files, err := util.GetFilesMap(dir)
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if bytes.Contains(file, []byte(proxy.SecretName)) {
			return true, nil
		}
	}
	return false, nil
}

// configureChart writes the SDK's extraEnv at the root or under the
// dependency name (possibly an alias). Never copy the rest of the chart
// defaults, which may include credentials and unrelated vendor settings.
func sdkProxyValues(defaults []byte) ([]byte, error) {
	if !bytes.Contains(defaults, []byte(proxy.SecretName)) {
		return nil, nil
	}
	var values map[string]any
	if err := yaml.Unmarshal(defaults, &values); err != nil {
		return nil, errors.New("cannot read SDK proxy values")
	}
	overrides := map[string]any{}
	if env := proxyEnv(values); env != nil {
		overrides["extraEnv"] = env
	}
	for key, value := range values {
		if child, ok := value.(map[string]any); ok {
			if env := proxyEnv(child); env != nil {
				overrides[key] = map[string]any{"extraEnv": env}
			}
		}
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return json.Marshal(overrides)
}

func proxyEnv(values map[string]any) []any {
	env, _ := values["extraEnv"].([]any)
	for _, item := range env {
		entry, _ := item.(map[string]any)
		name, _, _ := unstructured.NestedString(entry, "valueFrom", "secretKeyRef", "name")
		key, _, _ := unstructured.NestedString(entry, "valueFrom", "secretKeyRef", "key")
		if name == proxy.SecretName && (key == "HTTP_PROXY" || key == "HTTPS_PROXY") && entry["name"] == key {
			return env
		}
	}
	return nil
}

// With no new values Helm implicitly reuses the previous release config.
// An SDK override file would disable that behavior, so make reuse explicit
// in that case. Otherwise leave the caller's reset/reuse policy intact.
func proxyValueReuse(flags []string, valuesPath string) (explicit, implicit bool, err error) {
	var reuse, resetThenReuse, reset, hasValues bool
	for _, flag := range flags {
		name, value, assigned := strings.Cut(flag, "=")
		enabled, _ := strconv.ParseBool(value)
		switch name {
		case "--reuse-values":
			reuse = !assigned || enabled
		case "--reset-then-reuse-values":
			resetThenReuse = !assigned || enabled
		case "--reset-values":
			reset = !assigned || enabled
		case "--values", "--set", "--set-string", "--set-file", "--set-json", "--set-literal":
			hasValues = true
		default:
			if strings.HasPrefix(flag, "-f") {
				hasValues = true
			}
		}
	}
	if reset {
		return false, false, nil
	}
	if reuse || resetThenReuse || hasValues {
		return reuse || resetThenReuse, false, nil
	}
	file, err := os.Open(valuesPath)
	if err != nil {
		return false, false, err
	}
	defer file.Close()
	values, err := loader.LoadValues(file)
	if err != nil {
		return false, false, errors.New("cannot read Helm chart values")
	}
	return false, len(values) == 0, nil
}

// A saved install render cannot account for reused release values, upgrade
// flags or the current cluster. Ask the same Helm binary for the effective
// manifest. Never log or save the preview: even with --hide-secret, Helm
// can include the previous release's plaintext defaults in its JSON.
func prepareHelmProxy(args []string, prepare operatortypes.PrepareHelmRelease) error {
	for _, arg := range args {
		if arg == "--dry-run" || strings.HasPrefix(arg, "--dry-run=") {
			return errors.New("cannot override --dry-run for SDK proxy preparation")
		}
	}
	preview := []string{"upgrade", "--dry-run=server", "--hide-secret"}
	preview = append(preview, args[1:]...)
	stdout, _, err := runHelm(append(preview, "--output=json")...)
	if err != nil {
		return fmt.Errorf("preview Helm release: %w", err)
	}
	var release struct {
		Name, Namespace, Manifest string
	}
	if err := json.Unmarshal(stdout, &release); err != nil || release.Name == "" || release.Namespace == "" {
		return errors.New("invalid Helm release preview")
	}
	return prepare(release.Name, release.Namespace, []byte(release.Manifest))
}
