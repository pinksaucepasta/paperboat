//go:build !linux

package daemoncmd

import (
	"errors"

	"github.com/spf13/cobra"
)

// macOS and Windows always run pb as a service (launchd, the Windows service).
func hasServiceManager() bool { return true }

func runDetachedDaemonStart(*cobra.Command) error {
	return errors.New("no service manager to start Paperboat with")
}
