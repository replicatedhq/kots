package proxy

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
)

// DirUsesSecret checks rendered v1beta1 chart templates and pull output.
// The operator verifies the actual consuming Deployment before any writes.
func DirUsesSecret(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if UsesSecret(data) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

func UsesSecret(manifests []byte) bool {
	return bytes.Contains(manifests, []byte(SecretName)) && bytes.Contains(manifests, []byte("secretKeyRef"))
}

// SetupInstructions are shared by standalone pull and GitOps exports, which
// are applied without the operator that normally provisions this Secret.
const SetupInstructions = `Before applying, create the ` + SecretName + ` Secret in each namespace where a Deployment references it. Create missing namespaces first.
Save each required proxy URL as HTTP_PROXY=value or HTTPS_PROXY=value in a private file outside the application directory and Git.
kubectl -n NAMESPACE create secret generic ` + SecretName + ` --from-env-file=/secure/path/proxy.env
After rotating credentials, update the Secret and restart the affected Deployments.`
