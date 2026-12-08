//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// startUserDaemonWithoutSystemd starts a non-root user's daemon after pairing on a host without systemd and waits
// until it serves this version, as pairing does after installing its services elsewhere.
func startUserDaemonWithoutSystemd(ctx context.Context, stderr io.Writer, stateRoot string) (err error) {
	step := newPairStep(stderr, "Starting Paperboat for this user...")
	step.spin()
	defer func() { step.end(err == nil) }()
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	if err := noSystemdDaemonInstaller(cfg)(ctx); err != nil {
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
	if err := startUserSupervisorDetached(ctx, cfg.ServerURL, stateRoot); err != nil {
		return runtimeFailure("starting the Paperboat machine service for this user failed", err)
	}
	fmt.Fprintln(stderr, "Enrollment accepted. This machine has no systemd, so Paperboat runs as this user's own background service.")
	fmt.Fprintln(stderr, pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate))
	return nil
}

// installNoSystemdDaemon writes this account's daemon declaration and starts it detached; replaced in tests.
var installNoSystemdDaemon = localdaemon.InstallSystemService

// noSystemdDaemonInstaller installs and starts the daemon on a host without systemd. Unlike
// bootstrapLocalDaemonInstaller it does not skip when the system release binary is missing: a container runs pb from
// wherever it was copied (/usr/local/bin/pb) and never has /usr/local/libexec/paperboat, and no runtime installation
// follows here to write it. Skipping left no daemon at all, so pairing waited out daemonBindWindow (2026.12.08.1).
func noSystemdDaemonInstaller(cfg *config.Config) func(context.Context) error {
	return func(ctx context.Context) error {
		executable, err := liveExecutable(os.Executable, systemWorkerExecutable())
		if err != nil {
			return err
		}
		return installNoSystemdDaemon(ctx, executable, cfg.Path(), cfg.ServerURL)
	}
}

// StartContainerDaemon installs and starts this account's background daemon on a host without systemd (idempotent:
// one instance runs per declaration). pb daemon start uses it after a container restart.
func StartContainerDaemon(ctx context.Context, cfg *config.Config) error {
	return noSystemdDaemonInstaller(cfg)(ctx)
}
