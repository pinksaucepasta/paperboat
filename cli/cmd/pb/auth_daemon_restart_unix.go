//go:build linux || darwin

package main

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// replaceDaemonForSignIn and inspectDaemonForSignIn are seams for tests.
var (
	replaceDaemonForSignIn = localdaemon.ReplaceSystemService
	inspectDaemonForSignIn = localdaemon.InspectSystemService
)

// restartDaemonForNewSignIn restarts the daemon so it starts from the new sign-in, the way pairing rebinds a new
// enrollment: the system unit stays loaded and the service manager starts the daemon again. Stopping the unit and
// then running the install step left the daemon stopped, because that step only checks the unit the privileged
// install wrote; every pb command then said the local service was not running (F19-07). Without an installed
// service, or with its daemon stopped (`pb service stop`), there is nothing to restart and no old identity serving;
// the start that follows reports it at once instead of waiting out the restart window.
func restartDaemonForNewSignIn(ctx context.Context, cfg *config.Config) error {
	executable, configPath, server, err := localDaemonLaunchValues(cfg)
	if err != nil {
		return err
	}
	if state, inspectErr := inspectDaemonForSignIn(ctx, executable); inspectErr == nil && state.Installed && !state.Running {
		return nil
	}
	_, err = replaceDaemonForSignIn(ctx, executable, configPath, server, "")
	if err == nil || errors.Is(err, localdaemon.ErrSystemServiceMissing) {
		return nil
	}
	// The restart failed: never leave the previous sign-in's daemon serving the new one. Stop it, so the start that
	// follows (or a later `pb login`) cannot accept the old daemon as already running.
	return errors.Join(err, stopDaemonForNewSignIn(ctx))
}
