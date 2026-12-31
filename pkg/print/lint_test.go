package print

import (
	"testing"

	"github.com/replicatedhq/kots/pkg/lint/types"
	"github.com/stretchr/testify/require"
)

func TestMarshalLintYAMLTwoSpaceIndent(t *testing.T) {
	// yaml.v3's encoder defaults to 4-space indentation; the lint output
	// must keep the yaml.v2 layout (2 spaces) that golden files and
	// scripts parsing `kots lint --output yaml` rely on.
	result := &types.LintResult{
		LintExpressions: []types.LintExpression{
			{
				Rule:    "invalid-yaml",
				Type:    "error",
				Message: "mapping key already defined",
				Path:    "duplicate.yaml",
			},
		},
		IsComplete: true,
	}

	output, err := marshalLintYAML(result)
	require.NoError(t, err)

	// Field names lowercase identically under yaml.v2 and v3 (the struct
	// only has json tags); the pinned format is the 2-space indentation.
	require.Contains(t, string(output), "lintexpressions:")
	require.Contains(t, string(output), "\n  - rule: invalid-yaml") // 2-space sequence indent
	require.NotContains(t, string(output), "\n    - rule:")         // v3 default 4-space indent
	require.Contains(t, string(output), "iscomplete: true")

	// scalar fields under the sequence item are indented consistently at 2
	require.Contains(t, string(output), "\n    type: error")
}
