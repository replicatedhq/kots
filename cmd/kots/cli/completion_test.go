package cli

import (
	"bytes"
	"errors"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

type completionErrorWriter struct{ err error }

func (w completionErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestCompletionUsesCommandOutput(t *testing.T) {
	for _, shell := range CompletionCmd().ValidArgs {
		t.Run(shell, func(t *testing.T) {
			root := &cobra.Command{Use: "kots"}
			root.AddCommand(CompletionCmd())
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetArgs([]string{"completion", shell})

			require.NoError(t, root.Execute())
			require.Contains(t, output.String(), "kots")
		})
	}
}

func TestCompletionReportsWriteFailure(t *testing.T) {
	for _, shell := range CompletionCmd().ValidArgs {
		t.Run(shell, func(t *testing.T) {
			root := &cobra.Command{Use: "kots", SilenceErrors: true, SilenceUsage: true}
			root.AddCommand(CompletionCmd())
			errWrite := errors.New("completion writer failed")
			root.SetOut(completionErrorWriter{err: errWrite})
			root.SetArgs([]string{"completion", shell})

			require.ErrorIs(t, root.Execute(), errWrite)
		})
	}
}
