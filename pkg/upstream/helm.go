package upstream

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	"github.com/replicatedhq/kots/pkg/archiveutil"
	"github.com/replicatedhq/kots/pkg/kotsutil"
	"github.com/replicatedhq/kots/pkg/proxy"
	"github.com/replicatedhq/kots/pkg/upstream/types"
	"github.com/replicatedhq/kots/pkg/util"
	"go.yaml.in/yaml/v3"
)

// configureChart will configure the chart archive (values.yaml),
// repackage it, and return the updated content of the chart
func configureChart(chartContent []byte, u *types.Upstream, options types.WriteOptions) ([]byte, error) {
	replicatedChartName, isSubchart, err := findReplicatedChart(bytes.NewReader(chartContent), u.ReplicatedChartNames)
	if err != nil {
		return nil, errors.Wrap(err, "find replicated chart")
	}
	if replicatedChartName == "" {
		return chartContent, nil
	}

	chartValues, pathInArchive, extractedArchiveRoot, err := findTopLevelChartValues(bytes.NewReader(chartContent))
	if err != nil {
		return nil, errors.Wrap(err, "find top level chart values")
	}
	defer os.RemoveAll(extractedArchiveRoot)

	updatedValues, err := configureChartValues(chartValues, replicatedChartName, isSubchart, u, options)
	if err != nil {
		return nil, errors.Wrap(err, "configure values yaml")
	}

	if err := os.WriteFile(filepath.Join(extractedArchiveRoot, pathInArchive), updatedValues, 0644); err != nil {
		return nil, errors.Wrap(err, "write configured values.yaml")
	}

	updatedArchive, err := packageChartArchive(extractedArchiveRoot)
	if err != nil {
		return nil, errors.Wrap(err, "package chart archive")
	}
	defer os.RemoveAll(updatedArchive)

	updatedContents, err := os.ReadFile(updatedArchive)
	if err != nil {
		return nil, errors.Wrap(err, "read updated archive")
	}

	return updatedContents, nil
}

// findReplicatedChart will look for the replicated chart in the archive
// and return the values key for the replicated chart and whether it is a
// subchart. The values key is the chart name, except when the chart is
// included as a subchart with an alias declared on the dependency in the
// parent's Chart.yaml — helm uses the alias as the values key in that case.
func findReplicatedChart(chartArchive io.Reader, replicatedChartNames []string) (string, bool, error) {
	gzReader, err := gzip.NewReader(chartArchive)
	if err != nil {
		return "", false, errors.Wrap(err, "failed to create gzip reader")
	}
	defer gzReader.Close()

	// dependencies declared in the top-level Chart.yaml; used to look up an
	// alias for a matched subchart, since helm uses the alias as the values key.
	var topLevelDeps []struct {
		Name  string `json:"name" yaml:"name"`
		Alias string `json:"alias" yaml:"alias"`
	}

	type chartFile struct {
		path      string
		parts     []string
		chartName string
		deps      []struct {
			Name  string `json:"name" yaml:"name"`
			Alias string `json:"alias" yaml:"alias"`
		}
	}
	var chartFiles []chartFile

	tarReader := tar.NewReader(gzReader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false, errors.Wrap(err, "failed to read header from tar")
		}

		switch header.Typeflag {
		case tar.TypeReg:
			if filepath.Base(header.Name) != "Chart.yaml" {
				continue
			}

			// we only care about the root Chart.yaml file or the Chart.yaml file of direct subcharts (not subsubcharts)
			parts := strings.Split(header.Name, string(os.PathSeparator)) // e.g. replicated/Chart.yaml or nginx/charts/replicated/Chart.yaml
			if len(parts) != 2 && len(parts) != 4 {
				continue
			}

			content, err := io.ReadAll(tarReader)
			if err != nil {
				return "", false, errors.Wrapf(err, "failed to read file %s", header.Name)
			}

			chartInfo := struct {
				ChartName    string `json:"name" yaml:"name"`
				Dependencies []struct {
					Name  string `json:"name" yaml:"name"`
					Alias string `json:"alias" yaml:"alias"`
				} `json:"dependencies" yaml:"dependencies"`
			}{}
			if err := yaml.Unmarshal(content, &chartInfo); err != nil {
				return "", false, errors.Wrapf(err, "failed to unmarshal %s", header.Name)
			}

			chartFiles = append(chartFiles, chartFile{
				path:      header.Name,
				parts:     parts,
				chartName: chartInfo.ChartName,
				deps:      chartInfo.Dependencies,
			})
		}
	}

	// Process root Chart.yaml first to populate topLevelDeps, then subcharts.
	// This ensures alias lookups work correctly regardless of tar entry order.
	for _, cf := range chartFiles {
		if len(cf.parts) == 2 {
			topLevelDeps = cf.deps
			break
		}
	}

	for _, cf := range chartFiles {
		for _, replicatedChartName := range replicatedChartNames {
			if cf.chartName == replicatedChartName {
				isSubchart := len(cf.parts) == 4
				valuesKey := replicatedChartName
				if isSubchart {
					for _, dep := range topLevelDeps {
						if dep.Name == replicatedChartName && dep.Alias != "" {
							valuesKey = dep.Alias
							break
						}
					}
				}
				return valuesKey, isSubchart, nil
			}
		}
	}

	return "", false, nil
}

func findTopLevelChartValues(r io.Reader) (valuesYaml []byte, pathInArchive string, workspace string, finalErr error) {
	workspace, err := os.MkdirTemp("", "extracted-chart-")
	if err != nil {
		finalErr = errors.Wrap(err, "failed to create temp directory")
		return
	}

	defer func() {
		if finalErr != nil {
			os.RemoveAll(workspace)
			workspace = ""
		}
	}()

	gzReader, err := gzip.NewReader(r)
	if err != nil {
		finalErr = errors.Wrap(err, "failed to create gzip reader")
		return
	}

	tarReader := tar.NewReader(gzReader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			finalErr = errors.Wrap(err, "failed to read header from tar")
			return
		}

		switch header.Typeflag {
		case tar.TypeDir:
			dirPath, err := archiveutil.SafeArchivePath(workspace, header.Name)
			if err != nil {
				finalErr = errors.Wrapf(err, "invalid archive entry %q", header.Name)
				return
			}
			if err := os.MkdirAll(dirPath, fs.FileMode(header.Mode)); err != nil {
				finalErr = errors.Wrap(err, "failed to create directory from archive")
				return
			}
		case tar.TypeReg:
			filePath, err := archiveutil.SafeArchivePath(workspace, header.Name)
			if err != nil {
				finalErr = errors.Wrapf(err, "invalid archive entry %q", header.Name)
				return
			}

			content, err := io.ReadAll(tarReader)
			if err != nil {
				finalErr = errors.Wrap(err, "failed to read file")
				return
			}

			relPath, err := filepath.Rel(workspace, filePath)
			if err != nil {
				finalErr = errors.Wrapf(err, "invalid archive entry %q", header.Name)
				return
			}
			if filepath.Base(relPath) == "values.yaml" {
				// only get the values.yaml from the top level chart
				p := filepath.Dir(relPath)
				if !strings.Contains(p, string(os.PathSeparator)) {
					pathInArchive = relPath
					valuesYaml = content
				}
			}

			dir := filepath.Dir(filePath)
			if err := os.MkdirAll(dir, 0700); err != nil {
				finalErr = errors.Wrap(err, "failed to create directory from filename")
				return
			}

			outFile, err := os.Create(filePath)
			if err != nil {
				finalErr = errors.Wrap(err, "failed to create file")
				return
			}
			defer outFile.Close()
			if err := os.WriteFile(outFile.Name(), content, header.FileInfo().Mode()); err != nil {
				finalErr = errors.Wrap(err, "failed to write file")
				return
			}
		}
	}

	return
}

func configureChartValues(valuesYAML []byte, replicatedChartName string, isSubchart bool, u *types.Upstream, options types.WriteOptions) ([]byte, error) {
	// unmarshal to insert the replicated values
	var valuesNode yaml.Node
	if err := yaml.Unmarshal([]byte(valuesYAML), &valuesNode); err != nil {
		return nil, errors.Wrap(err, "unmarshal values")
	}

	if len(valuesNode.Content) == 0 {
		return nil, errors.New("no content")
	}

	if replicatedChartName != "" {
		err := addReplicatedValues(valuesNode.Content[0], replicatedChartName, isSubchart, u, options)
		if err != nil {
			return nil, errors.Wrap(err, "add replicated values")
		}
	}

	if err := addGlobalReplicatedValues(valuesNode.Content[0], u, options); err != nil {
		return nil, errors.Wrap(err, "add global replicated values")
	}

	updatedValues, err := kotsutil.NodeToYAML(&valuesNode)
	if err != nil {
		return nil, errors.Wrap(err, "node to yaml")
	}

	return updatedValues, nil
}

func addReplicatedValues(doc *yaml.Node, replicatedChartName string, isSubchart bool, u *types.Upstream, options types.WriteOptions) error {
	replicatedValues, err := buildReplicatedValues(u, options)
	if err != nil {
		return errors.Wrap(err, "build replicated values")
	}

	targetNode := doc
	hasReplicatedValues := false
	v := replicatedValues

	// if replicated sdk is included as a subchart,
	// we make sure to add the values under the subchart name
	// as helm expects the field name to match the subchart name
	if isSubchart {
		for i, n := range doc.Content {
			if n.Value == replicatedChartName { // check if field already exists
				targetNode = doc.Content[i+1]
				hasReplicatedValues = true
				break
			}
		}
		if !hasReplicatedValues {
			v = map[string]interface{}{
				replicatedChartName: replicatedValues,
			}
		}
	}

	additionalYAML, err := yaml.Marshal(v)
	if err != nil {
		return errors.Wrap(err, "marshal additional values")
	}

	var additionalNode yaml.Node
	if err := yaml.Unmarshal([]byte(additionalYAML), &additionalNode); err != nil {
		return errors.Wrap(err, "unmarshal additional values")
	}

	if !hasReplicatedValues && isSubchart {
		targetNode.Content = append(targetNode.Content, additionalNode.Content[0].Content...)
	} else {
		targetNode.Content = kotsutil.MergeYAMLNodes(targetNode.Content, additionalNode.Content[0].Content)
	}

	return nil
}

func buildReplicatedValues(u *types.Upstream, options types.WriteOptions) (map[string]interface{}, error) {
	replicatedValues := map[string]interface{}{
		"replicatedID": options.KotsadmID,
		"appID":        options.AppID,
		"isAirgap":     options.IsAirgap,
	}

	// only add the license if this is an airgap install
	// because the airgap builder doesn't have the license context
	if !u.License.IsEmpty() && options.IsAirgap {
		licenseData := u.LicenseData
		if len(licenseData) == 0 {
			var err error
			licenseData, err = MustMarshalLicenseWrapper(u.License)
			if err != nil {
				return nil, errors.Wrap(err, "failed to marshal license")
			}
		}
		replicatedValues["license"] = string(licenseData)
	}

	if options.PrivateCAsConfigmap != "" {
		replicatedValues["privateCAConfigmap"] = options.PrivateCAsConfigmap
	}

	if util.IsEmbeddedCluster() {
		replicatedValues["clusterRole"] = "kotsadm-role"
	}

	// Helm values are also saved in the version archive. Only the operator
	// writes the Secret, after rendering has resolved the SDK namespace.
	replicatedValues["extraEnv"] = []map[string]any{
		proxyEnv("HTTP_PROXY", options.HTTPProxyEnvValue),
		proxyEnv("HTTPS_PROXY", options.HTTPSProxyEnvValue),
		proxyEnv("NO_PROXY", options.NoProxyEnvValue),
	}

	return replicatedValues, nil
}

func proxyEnv(name, value string) map[string]any {
	env := proxy.Env(name, value)
	if env.ValueFrom == nil {
		return map[string]any{"name": name, "value": value}
	}
	ref := env.ValueFrom.SecretKeyRef
	return map[string]any{"name": name, "valueFrom": map[string]any{
		"secretKeyRef": map[string]string{"name": ref.Name, "key": ref.Key},
	}}
}

func addGlobalReplicatedValues(doc *yaml.Node, u *types.Upstream, options types.WriteOptions) error {
	globalReplicatedValues, err := buildGlobalReplicatedValues(u, options)
	if err != nil {
		return errors.Wrap(err, "build global replicated values")
	}
	if len(globalReplicatedValues) == 0 {
		return nil
	}

	targetNode := doc
	hasGlobal := false
	for i, n := range doc.Content {
		if n.Value == "global" {
			targetNode = doc.Content[i+1]
			hasGlobal = true
			break
		}
	}

	hasGlobalReplicated := false
	if hasGlobal {
		for i, n := range targetNode.Content {
			if n.Value == "replicated" {
				targetNode = targetNode.Content[i+1]
				hasGlobalReplicated = true
				break
			}
		}
	}

	v := globalReplicatedValues
	if !hasGlobalReplicated {
		v = map[string]interface{}{
			"replicated": v,
		}
		if !hasGlobal {
			v = map[string]interface{}{
				"global": v,
			}
		}
	}

	additionalYAML, err := yaml.Marshal(v)
	if err != nil {
		return errors.Wrap(err, "marshal additional values")
	}

	var additionalNode yaml.Node
	if err := yaml.Unmarshal([]byte(additionalYAML), &additionalNode); err != nil {
		return errors.Wrap(err, "unmarshal additional values")
	}

	if hasGlobalReplicated || hasGlobal {
		targetNode.Content = kotsutil.MergeYAMLNodes(targetNode.Content, additionalNode.Content[0].Content)
	} else {
		targetNode.Content = append(targetNode.Content, additionalNode.Content[0].Content...)
	}

	return nil
}

func buildGlobalReplicatedValues(u *types.Upstream, options types.WriteOptions) (map[string]interface{}, error) {
	globalReplicatedValues := map[string]interface{}{}

	// only add license related info if this is an airgap install
	// because the airgap builder doesn't have the license context
	if !u.License.IsEmpty() && options.IsAirgap {
		globalReplicatedValues["channelName"] = u.License.GetChannelName()
		globalReplicatedValues["customerName"] = u.License.GetCustomerName()
		globalReplicatedValues["customerEmail"] = u.License.GetCustomerEmail()
		globalReplicatedValues["licenseID"] = u.License.GetLicenseID()
		globalReplicatedValues["licenseType"] = u.License.GetLicenseType()

		// Build license fields using wrapper methods to properly handle both V1 and V2 entitlements
		wrappedEntitlements := u.License.GetEntitlements()
		licenseFields := make(map[string]interface{})
		for key, wrapper := range wrappedEntitlements {
			// SDK is using it's own types so we have to adapt
			// https://github.com/replicatedhq/replicated-sdk/blob/f83579fa4a937f19693929657ba9bae66046ce70/pkg/license/types/types.go#L3-L16

			entitlement := map[string]interface{}{
				"name":        key,
				"title":       wrapper.GetTitle(),
				"description": wrapper.GetDescription(),
				"valueType":   wrapper.GetValueType(),
				"value":       wrapper.GetValue(),
			}

			signature := map[string]interface{}{}
			if wrapper.V1 != nil && wrapper.V1.Signature.V1 != nil && len(wrapper.V1.Signature.V1) > 0 {
				signature["v1"] = base64.StdEncoding.EncodeToString(wrapper.V1.Signature.V1)
			}
			if wrapper.V2 != nil && wrapper.V2.Signature.V2 != nil {
				signature["v2"] = base64.StdEncoding.EncodeToString(wrapper.V2.Signature.V2)
			}
			entitlement["signature"] = signature

			licenseFields[key] = entitlement
		}

		globalReplicatedValues["licenseFields"] = licenseFields

		// add docker config json
		licenseID := u.License.GetLicenseID()
		auth := fmt.Sprintf("%s:%s", "LICENSE_ID", licenseID)
		encodedAuth := base64.StdEncoding.EncodeToString([]byte(auth))
		dockercfg := map[string]interface{}{
			"auths": map[string]interface{}{
				u.ReplicatedProxyDomain: map[string]string{
					"auth": encodedAuth,
				},
				u.ReplicatedRegistryDomain: map[string]string{
					"auth": encodedAuth,
				},
			},
		}

		b, err := json.Marshal(dockercfg)
		if err != nil {
			return nil, errors.Wrap(err, "failed to marshal dockercfg")
		}

		globalReplicatedValues["dockerconfigjson"] = base64.StdEncoding.EncodeToString(b)
	}

	return globalReplicatedValues, nil
}

func packageChartArchive(extractedArchiveRoot string) (string, error) {
	configuredChartArchive, err := os.CreateTemp("", "configured-chart-")
	if err != nil {
		return "", errors.Wrap(err, "create temp file")
	}

	gzipWriter := gzip.NewWriter(configuredChartArchive)
	defer gzipWriter.Close()

	tarWriter := tar.NewWriter(gzipWriter)
	defer tarWriter.Close()

	err = filepath.Walk(extractedArchiveRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() {
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			return errors.Wrapf(err, "open file '%s'", path)
		}
		defer file.Close()

		rel, err := filepath.Rel(extractedArchiveRoot, path)
		if err != nil {
			return errors.New(fmt.Sprintf("Could not get relative path for file '%s', got error '%s'", path, err.Error()))
		}

		header := &tar.Header{
			Name:    rel,
			Size:    info.Size(),
			Mode:    int64(info.Mode()),
			ModTime: info.ModTime(),
		}

		err = tarWriter.WriteHeader(header)
		if err != nil {
			return errors.New(fmt.Sprintf("Could not write header for file '%s', got error '%s'", path, err.Error()))
		}

		_, err = io.Copy(tarWriter, file)
		if err != nil {
			return errors.New(fmt.Sprintf("Could not copy the file '%s' data to the tarball, got error '%s'", path, err.Error()))
		}

		return nil
	})
	if err != nil {
		return "", errors.Wrap(err, "walk file tree")
	}

	return configuredChartArchive.Name(), nil
}
