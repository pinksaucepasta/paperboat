//go:build !linux

package daemoncmd

import (
	"errors"

	"github.com/spf13/cobra"
)

func runDaemonStart(*cobra.Command) error {
	return errors.New("pb daemon start is for Linux containers only; use pb service start here")
}
