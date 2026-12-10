//go:build linux || darwin

package hostinstall

import (
	"context"
	"fmt"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// StartStoppedService starts paperboatd's installed unit when the service manager has it stopped (systemctl stop,
// launchctl bootout), the way install starts it, and waits until paperboatd answers (pb doctor --repair, P-14). A
// running unit is left alone. Without systemd (a container) there is no unit and nothing to do. A missing unit is
// ErrNotInstalled; starting needs root (ErrNotPrivileged), checking does not.
func StartStoppedService(ctx context.Context) error {
	return newUnixHost().startStopped(ctx, os.Geteuid())
}

func (h unixHost) startStopped(ctx context.Context, euid int) error {
	if h.platform != "darwin" && !h.managedUnit {
		return nil
	}
	if !exists(h.unitPath) {
		return ErrNotInstalled
	}
	if h.unitRunning(ctx) {
		return nil
	}
	if euid != 0 {
		return ErrNotPrivileged
	}
	if err := h.startUnit(ctx, h.unitDisabled(ctx)); err != nil {
		return fmt.Errorf("starting the Paperboat service: %w", err)
	}
	return h.waitReady(ctx)
}

// unitRunning asks the service manager whether paperboatd's unit runs. launchd keeps a loaded KeepAlive job running,
// so a loaded job counts; bootout unloads it.
func (h unixHost) unitRunning(ctx context.Context) bool {
	if h.platform == "darwin" {
		return h.run(ctx, "/bin/launchctl", "print", h.launchdTarget()) == nil
	}
	return h.run(ctx, "systemctl", "is-active", "--quiet", service.PaperboatdSystemdUnit) == nil
}
