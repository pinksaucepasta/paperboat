//go:build !linux

package daemoncmd

import (
	"context"
	"errors"
	"io"

	"github.com/spf13/cobra"
)

// macOS and Windows always run pb as a service (launchd, the Windows service).
func hasServiceManager() bool { return true }

func runDetachedDaemonStart(*cobra.Command, io.Writer) error {
	return errors.New("no service manager to start Paperboat with")
}

// StartContainerSupervisor is Linux only: macOS and Windows always have a service manager.
func StartContainerSupervisor(context.Context, string) error {
	return errors.New("no service manager to start Paperboat with")
}

// RemoveStartLog removes nothing here: only Linux starts a detached daemon that writes a log.
func RemoveStartLog() error { return nil }
