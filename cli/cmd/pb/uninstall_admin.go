package main

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// uninstallStopTimeout bounds paperboatd stopping both children for an uninstall.
const uninstallStopTimeout = 6 * time.Minute

// processIsAdmin reports whether this pb runs as root (Unix) or with an elevated administrator token (Windows):
// only then may it remove the installation itself, or confirm the managed-SSH owner for login's pairing. A variable
// for tests.
var processIsAdmin = currentProcessIsAdmin

// requireAdmin re-runs this command elevated (or prints the exact command) when the service is not there to answer
// the role check itself. A variable for tests.
var requireAdmin = adminclient.RequireAdmin

// userMode reports a non-root user-mode process (usermode.Enabled). A variable so tests do not depend on the real uid.
var userMode = usermode.Enabled

// stopServiceForUninstall asks paperboatd to stop its children for an uninstall (OpUninstall, administrator only).
// A non-administrator is re-run elevated by adminDo's escalation. When paperboatd is not running, an administrator
// continues with the removal and anyone else is escalated the same way, except in user mode: there the installation
// is the user's own (hostinstall.Uninstall allows it), so the user removes it without sudo.
func stopServiceForUninstall(ctx context.Context) error {
	if processIsAdmin() && !userMode() {
		if err := refuseWhileAnInstallRuns(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), uninstallStopTimeout)
	defer cancel()
	_, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpUninstall})
	if err == nil {
		return nil
	}
	if !errors.Is(err, adminapi.ErrUnavailable) {
		return err
	}
	if processIsAdmin() || userMode() {
		return nil
	}
	return requireAdmin(ctx)
}

// refuseWhileAnInstallRuns ends an administrator's pb uninstall (also the sudo or UAC re-run of a user's) before it
// changes anything while another install, uninstall or update holds the install lock, or the lock cannot be taken at
// all: hostinstall.Uninstall takes the same lock for the removal and would fail on it after the earlier steps ran.
func refuseWhileAnInstallRuns() error {
	release, err := installlock.Try()
	if errors.Is(err, installlock.ErrBusy) {
		return commandPreparationFailure{step: prepareInstallRunning, cause: err}
	}
	if err != nil {
		return err
	}
	_ = release()
	return nil
}
