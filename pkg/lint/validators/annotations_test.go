package validators

import (
	"testing"

	"github.com/replicatedhq/kots/pkg/lint/types"
	"github.com/stretchr/testify/require"
)

func TestValidateAnnotations_v3MapTyping(t *testing.T) {
	// yaml.v3 decodes nested mappings as map[string]interface{}; the
	// assertions must match or the validator silently skips every spec.
	specFiles := types.SpecFiles{
		{
			Name: "deployment.yaml",
			Path: "deployment.yaml",
			Content: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: example
  annotations:
    kots.io/creation-phase: not-an-integer
`,
		},
	}

	lintExpressions, err := ValidateAnnotations(specFiles)
	require.NoError(t, err)
	require.Len(t, lintExpressions, 1)
	require.Equal(t, "deployment-phase-annotation", lintExpressions[0].Rule)
	require.Equal(t, "error", lintExpressions[0].Type)
	require.Equal(t, "deployment.yaml", lintExpressions[0].Path)
}

func TestValidateAnnotations_validValuesInRange(t *testing.T) {
	specFiles := types.SpecFiles{
		{
			Name: "deployment.yaml",
			Path: "deployment.yaml",
			Content: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: example
  annotations:
    kots.io/creation-phase: "2"
    kots.io/wait-for-properties: spec.replicas={.spec.replicas}
`,
		},
	}

	lintExpressions, err := ValidateAnnotations(specFiles)
	require.NoError(t, err)
	require.Empty(t, lintExpressions)
}

func TestValidateAnnotations_duplicateKeysReportedPerFile(t *testing.T) {
	// yaml.v3 rejects duplicate mapping keys that yaml.v2 accepted; the
	// error must surface as a lint expression for that file, not abort the
	// whole run, and other files must still be validated.
	specFiles := types.SpecFiles{
		{
			Name: "duplicate.yaml",
			Path: "duplicate.yaml",
			Content: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: example
metadata:
  name: duplicate
`,
		},
		{
			Name: "deployment.yaml",
			Path: "deployment.yaml",
			Content: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: example
  annotations:
    kots.io/creation-phase: also-not-an-integer
`,
		},
	}

	lintExpressions, err := ValidateAnnotations(specFiles)
	require.NoError(t, err)

	invalidYAML := lintExpressionsForRule(lintExpressions, "invalid-yaml")
	require.Len(t, invalidYAML, 1)
	require.Equal(t, "duplicate.yaml", invalidYAML[0].Path)
	require.Equal(t, "error", invalidYAML[0].Type)
	require.NotEmpty(t, invalidYAML[0].Message)

	// the sibling file is still validated despite the malformed one
	phase := lintExpressionsForRule(lintExpressions, "deployment-phase-annotation")
	require.Len(t, phase, 1)
	require.Equal(t, "deployment.yaml", phase[0].Path)
}
