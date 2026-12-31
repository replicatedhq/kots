// Package proxy keeps proxy credentials out of application version archives.
package proxy

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const SecretName = "replicated-sdk-proxy"

// A malformed URL with userinfo must never fall back to a plaintext value.
func HasCredentials(value string) bool {
	return strings.Contains(value, "@")
}

func Env(name, value string) corev1.EnvVar {
	if (name == "HTTP_PROXY" || name == "HTTPS_PROXY") && HasCredentials(value) {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: SecretName},
				Key:                  name,
			},
		}}
	}
	return corev1.EnvVar{Name: name, Value: value}
}

// SDKEnv identifies the complete extraEnv list written by KOTS, including
// older versions which injected both URLs as literals. Chart authors also
// use extraEnv, so never infer ownership from a proxy variable alone.
func SDKEnv(values map[string]any) []any {
	if _, ok := values["replicatedID"].(string); !ok {
		return nil
	}
	if _, ok := values["appID"].(string); !ok {
		return nil
	}
	if _, ok := values["isAirgap"].(bool); !ok {
		return nil
	}
	env, _ := values["extraEnv"].([]any)
	if len(env) != 3 {
		return nil
	}
	for i, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		entry, _ := env[i].(map[string]any)
		if entry["name"] != name || len(entry) > 2 {
			return nil
		}
		// Empty literal values can be omitted by EnvVar serialization.
		if _, ok := entry["value"].(string); ok || len(entry) == 1 {
			continue
		}
		source, _ := entry["valueFrom"].(map[string]any)
		ref, _ := source["secretKeyRef"].(map[string]any)
		if name == "NO_PROXY" || ref["name"] != SecretName || ref["key"] != name {
			return nil
		}
	}
	return env
}
