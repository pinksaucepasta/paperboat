//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// startUserDaemonWithoutSystemd starts a non-root user's daemon after pairing on a host without systemd and waits
// until it serves this version, as pairing does after installing its services elsewhere.
func startUserDaemonWithoutSystemd(ctx context.Context, stderr io.Writer) (err error) {
	step := newPairStep(stderr, "Starting Paperboat for this user...")
	step.spin()
	defer func() { step.end(err == nil) }()
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	if err := bootstrapLocalDaemonInstaller(cfg)(ctx); err != nil {
		return runtimeFailure("starting the Paperboat daemon for this user failed", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, daemonBindWindow)
	defer cancel()
	if err := awaitBoundDaemon(waitCtx, localdaemon.ProbeCurrentUserForUpdate, buildinfo.Version); err != nil {
		return err
	}
	// The machine itself (online presence, exec and ssh into it) runs in the supervisor `pb daemon --foreground`
	// runs, started detached on this state unless one already runs (an entrypoint, or the one enrolling).
	if enrolledByForegroundSupervisor() || foregroundRunning() {
		return nil
	}
	if err := startUserSupervisorDetached(ctx, cfg.ServerURL); err != nil {
		return runtimeFailure("starting the Paperboat machine service for this user failed", err)
	}
	fmt.Fprintln(stderr, "Enrollment accepted. This machine has no systemd, so Paperboat runs as this user's own background service.")
	fmt.Fprintln(stderr, pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate))
	return nil
}
