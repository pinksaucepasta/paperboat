//go:build !windows

package main

import (
	"context"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

func manageWindowsConfigService(context.Context, string, bool) (bool, error) { return false, nil }

// requireSystemService fails when the system units the privileged install step writes are not there.
func requireSystemService(ctx context.Context) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	state, err := localdaemon.InspectSystemService(ctx, executable)
	if err != nil {
		return err
	}
	if !state.Installed {
		return localdaemon.ErrSystemServiceMissing
	}
	return nil
}
