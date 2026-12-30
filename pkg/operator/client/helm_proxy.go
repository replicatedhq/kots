package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/spf13/pflag"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/cli/values"
)

// configureChart writes the SDK's extraEnv at the root or under the
// dependency name (possibly an alias). Never copy the rest of the chart
// defaults, which may include credentials and unrelated vendor settings.
func sdkProxyValues(values map[string]any) ([]byte, error) {
	overrides := map[string]any{}
	if env := proxy.SDKEnv(values); env != nil {
		overrides["extraEnv"] = env
	}
	for key, value := range values {
		if child, ok := value.(map[string]any); ok {
			if env := proxy.SDKEnv(child); env != nil {
				overrides[key] = map[string]any{"extraEnv": env}
			}
		}
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return json.Marshal(overrides)
}

// Let Helm resolve indexed keys, escaped names and multiple assignments.
// Only inspect inline overrides. Helm still reads the vendor's files itself.
func helmSetValues(args []string) (map[string]any, error) {
	var opts values.Options
	flags := pflag.NewFlagSet("upgrade", pflag.ContinueOnError)
	flags.ParseErrorsAllowlist.UnknownFlagsHandling = pflag.IgnoreUnknownFlag
	flags.StringArrayVar(&opts.Values, "set", nil, "")
	flags.StringArrayVar(&opts.StringValues, "set-string", nil, "")
	flags.StringArrayVar(&opts.JSONValues, "set-json", nil, "")
	flags.StringArrayVar(&opts.LiteralValues, "set-literal", nil, "")
	files := flags.StringArray("set-file", nil, "")
	if err := flags.Parse(args); err != nil {
		return nil, errors.New("cannot parse Helm value flags")
	}
	// Only the keys matter. Treat file paths as strings to avoid reading them.
	opts.StringValues = append(opts.StringValues, *files...)
	vendor, err := opts.MergeValues(nil)
	if err != nil {
		return nil, errors.New("cannot parse Helm value overrides")
	}
	return vendor, nil
}

// Helm replaces lists from chart defaults, but merges indexed --set flags
// into lists from -f. Leave a vendor-supplied SDK list out of our file so
// its first entry cannot inherit a proxy secretKeyRef.
func excludeVendorEnv(data []byte, vendor map[string]any) ([]byte, error) {
	var overrides map[string]any
	if err := json.Unmarshal(data, &overrides); err != nil {
		return nil, err
	}
	for key, value := range overrides {
		scope := vendor
		if _, subchart := value.(map[string]any); subchart {
			scope, _ = vendor[key].(map[string]any)
		}
		if _, ok := scope["extraEnv"]; ok {
			delete(overrides, key)
		}
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return json.Marshal(overrides)
}

// Reuse can replace even the SDK's chart defaults with a previous proxy.
// Pass this version's entire KOTS list first, including empty settings.
func proxyValueArgs(dir orderedDir, valuesPath string) ([]string, error) {
	vendor, err := helmSetValues(dir.UpgradeFlags)
	if err != nil {
		return nil, err
	}
	data := dir.proxyValues
	if len(vendor) > 0 {
		data, err = excludeVendorEnv(data, vendor)
		if err != nil || len(data) == 0 {
			return nil, err
		}
	}
	path := filepath.Join(filepath.Dir(valuesPath), "sdk-proxy-values.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return nil, err
	}
	args := []string{"-f", path}
	// With no user values, Helm would implicitly merge the previous
	// config. Keep that behavior when adding our own file. Explicit
	// --reset-values and --reuse-values take precedence over this flag.
	for _, flag := range dir.UpgradeFlags {
		if strings.HasPrefix(flag, "--set") || strings.HasPrefix(flag, "--values") || strings.HasPrefix(flag, "-f") {
			return args, nil
		}
	}
	file, err := os.Open(valuesPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values, err := loader.LoadValues(file)
	if err != nil {
		return nil, errors.New("cannot read Helm chart values")
	}
	if len(values) == 0 {
		args = append(args, "--reset-then-reuse-values")
	}
	return args, nil
}

// Register the running kotsadm binary only for this invocation. A server
// dry run cannot render resources whose CRDs are installed by this chart.
func proxyPostRenderer(root string, dir orderedDir) (string, error) {
	for _, flag := range dir.UpgradeFlags {
		name, _, _ := strings.Cut(flag, "=")
		switch name {
		case "--dry-run", "--post-renderer", "--post-renderer-args":
			return "", fmt.Errorf("%s cannot be combined with the authenticated SDK proxy post-renderer", name)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	plugin := filepath.Join(root, "kots-sdk-proxy")
	if err := os.Mkdir(plugin, 0700); err != nil {
		return "", err
	}
	manifest := fmt.Sprintf(`apiVersion: v1
type: postrenderer/v1
name: kots-sdk-proxy
version: 1.0.0
runtime: subprocess
runtimeConfig:
  platformCommand:
  - command: %q
    args: ["sdk-proxy", %q, %q]
`, executable, dir.ReleaseName, dir.Namespace)
	if err := os.WriteFile(filepath.Join(plugin, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		return "", err
	}
	return root + string(os.PathListSeparator) + cli.New().PluginsDirectory, nil
}
