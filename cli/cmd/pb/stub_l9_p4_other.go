//go:build !windows

package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

// stubRootUninstall stands in for hostinstall.Uninstall(ctx) until P5 lands (L9 removes this file).
func stubRootUninstall(command *cobra.Command) ([]string, error) {
	return hostruntimecmd.ExecutePurge(command.Context(), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
}
