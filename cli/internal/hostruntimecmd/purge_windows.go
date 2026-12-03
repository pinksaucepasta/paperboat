//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

func runPurgeCommand(ctx context.Context, args []string, _ io.Reader, _, stderr io.Writer) error {
	if len(args) != 0 {
		return errors.New("purge accepts no arguments")
	}
	if !elevation.IsCurrentProcessElevated() {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		return runElevatedStep(ctx, stderr, "Removing Paperboat's system services...", elevation.ActionPurge, nil, executable)
	}
	ownerSID, err := currentWindowsSID()
	if err != nil {
		return err
	}
	return hostinstall.Purge(ctx, ownerSID)
}
