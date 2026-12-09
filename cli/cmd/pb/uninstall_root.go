package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/spf13/cobra"
)

// rootUninstall is the removal the root CLI runs after paperboatd's OpUninstall stopped both children, or when the
// service is already down (Fable D15): hostinstall.Uninstall from P5 (Unix) and P6 (Windows).
var rootUninstall = func(command *cobra.Command) ([]string, error) { return nil, hostinstall.Uninstall(command.Context()) }
