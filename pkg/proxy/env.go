// Package proxy keeps proxy credentials out of application version archives.
package proxy

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const SecretName = "replicated-sdk-proxy"

// A malformed URL with userinfo must never fall back to a plaintext value.
func Env(name, value string) corev1.EnvVar {
	if (name == "HTTP_PROXY" || name == "HTTPS_PROXY") && strings.Contains(value, "@") {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: SecretName},
				Key:                  name,
			},
		}}
	}
	return corev1.EnvVar{Name: name, Value: value}
}
