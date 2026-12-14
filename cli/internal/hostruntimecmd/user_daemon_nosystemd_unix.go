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

// startUserDaemonWithoutSystemd runs Paperboat after pairing on a host without systemd: the one service, paperboatd
// (`pb daemon --foreground`), runs detached as this user unless one already runs (an entrypoint, or the one enrolling),
// and the host child it starts serves this version. There is no per-user daemon besides it.
func startUserDaemonWithoutSystemd(ctx context.Context, stderr io.Writer, stateRoot string) (err error) {
	step := newPairStep(stderr, "Starting Paperboat for this user...")
	step.spin()
	defer func() { step.end(err == nil) }()
	if foregroundRunning() { // also with PAPERBOAT_USER_MODE set (our image, a Paperboat terminal): a supervisor answers
		// A supervisor started by hand or by an entrypoint has no unit the probe below reads (it waited 60 s and
		// failed): have that supervisor's host serve the new enrollment, as on a systemd host.
		return restartEnrolledHost(ctx, stateRoot)
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	started := false
	if !enrolledByForegroundSupervisor() {
		if err := startUserSupervisorDetached(ctx, cfg.ServerURL, stateRoot); err != nil {
			return runtimeFailure("starting the Paperboat machine service for this user failed", err)
		}
		started = true
	}
	waitCtx, cancel := context.WithTimeout(ctx, daemonBindWindow)
	defer cancel()
	if err := awaitBoundDaemon(waitCtx, localdaemon.ProbeCurrentUserForUpdate, buildinfo.Version); err != nil {
		return err
	}
	if started {
		fmt.Fprintln(stderr, noSystemdStartedMessage)
		fmt.Fprintln(stderr, pairedMessage(ctx, localdaemon.ProbeCurrentUserForUpdate))
	}
	return nil
}

// noSystemdStartedMessage is what a pair that started Paperboat without systemd says. Nothing started from inside a
// container survives its restart, so it names the container's main command (docs/operations.md, the supplied image).
const noSystemdStartedMessage = "Enrollment accepted. This machine has no systemd, so Paperboat runs as this user's own background service.\n" +
	"In a container, keep it running across restarts by making `pb daemon --foreground` the container's main command."
