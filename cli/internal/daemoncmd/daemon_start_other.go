//go:build !linux

package daemoncmd

import (
	"errors"

	"github.com/spf13/cobra"
)

func daemonStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "start",
		Short:  "Start the Paperboat daemon in the background (Linux containers)",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			return errors.New("pb daemon start is for Linux containers without an init; use pb service start here")
		},
	}
}
