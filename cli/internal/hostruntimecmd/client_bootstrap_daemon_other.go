//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

func bootstrapLocalDaemonInstaller(cfg *config.Config) func(context.Context) error {
	return func(ctx context.Context) error {
		return onceSystemInstalled(systemWorkerExecutable(), func() error {
			executable, err := liveExecutable(os.Executable, systemWorkerExecutable())
			if err != nil {
				return err
			}
			return localdaemon.InstallSystemService(ctx, executable, cfg.Path(), cfg.ServerURL)
		})
	}
}

// onceSystemInstalled runs the daemon check only where a system pb exists, and lets a missing unit through. A computer `pb install` never ran on has
// neither it nor a daemon unit: the runtime installation that follows writes both, as on Windows. Checking there
// failed such a pairing before it began, on the account's own binary.
func onceSystemInstalled(systemExecutable string, check func() error) error {
	if _, err := os.Lstat(systemExecutable); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// A re-pair (or a pair after pb reset) keeps the system pb but its purge removed the daemon unit and the operator
	// record: the runtime installation that follows rewrites both, and binding checks the unit again after it. Failing
	// here stopped such a pair before that install ran (us-west-1 pair canary, 2026-12-07).
	if err := check(); err != nil && !errors.Is(err, localdaemon.ErrSystemServiceMissing) {
		return err
	}
	return nil
}

// daemonBindWindow is how long pairing waits for the installed daemon: its service cutover and start,
// then its first refresh, which on a slow control plane uses its whole budget. A fixed 45 s ended 2 s
// before a daemon on the shared account published its first state (test-r3b, 2026-10-22).
const daemonBindWindow = 30*time.Second + localdaemon.FirstRefreshBudget

// bindBootstrapDaemon completes canonical cutover only after the managed runtime
// is committed. A failure retains that usable installation and the bootstrap
// resume record so setup can retry daemon readiness without reenrollment.
func bindBootstrapDaemon(ctx context.Context, serverURL, expectedVersion string) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	restore, err := localdaemon.ReplaceSystemService(ctx, systemWorkerExecutable(), cfg.Path(), serverURL, "")
	if err != nil {
		var cleanupErr error
		if restore != nil {
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			cleanupErr = restore(recovery)
		}
		return withCleanup("restoring the previous local daemon after enrollment binding failed", runtimeFailure("binding the local daemon to the completed enrollment failed", err), cleanupErr)
	}
	return awaitBoundDaemon(ctx, localdaemon.ProbeCurrentUserForUpdate, expectedVersion)
}

// awaitBoundDaemon waits until probe shows the replaced daemon serving expectedVersion. On timeout it
// names what the last probe saw, so a failed pair says why and not only that time ran out.
func awaitBoundDaemon(ctx context.Context, probe func(context.Context) (localdaemon.UpdateProbe, error), expectedVersion string) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var lastProbe localdaemon.UpdateProbe
	var lastErr error
	for {
		state, err := probe(ctx)
		if err == nil && boundDaemonServing(state, expectedVersion) {
			return nil
		}
		if ctx.Err() == nil {
			lastProbe, lastErr = state, err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return fmt.Errorf("the installed local daemon did not answer: %w: %w", lastErr, ctx.Err())
			}
			if !lastProbe.Running {
				return fmt.Errorf("the installed local daemon service is not running: %w", ctx.Err())
			}
			if lastProbe.State == "degraded" && len(lastProbe.HealthTitles) > 0 {
				return fmt.Errorf("the installed local daemon is degraded (%s): %w", strings.Join(lastProbe.HealthTitles, "; "), ctx.Err())
			}
			return fmt.Errorf("the installed local daemon did not become ready at version %s (state %q, version %q): %w", expectedVersion, lastProbe.State, lastProbe.Version, ctx.Err())
		case <-ticker.C:
		}
	}
}

// boundDaemonServing reports that the installed daemon was replaced and runs the expected version for
// this enrollment: binding proves the cutover, not the control plane. A daemon still starting (its
// first refresh not published yet) or degraded only because the control plane does not answer yet is
// bound; on a slow server either can last longer than any fixed wait, and pairing reported failure on
// machines that worked (2026-10-22). A daemon degraded only in its local access to other machines is bound
// too: that item appears only after it read the machine list with the new enrollment, and the daemon retries
// it by itself (a test VM, 2026-11-05: a second OS user's pair failed and left an unfinished enrollment). The
// daemon's state stays visible in pb status and pb doctor. Not enrolled, degraded for another reason, the
// wrong version, or not running is not bound.
func boundDaemonServing(probe localdaemon.UpdateProbe, expectedVersion string) bool {
	if !probe.Running || probe.Version != expectedVersion {
		return false
	}
	return probe.State == "ready" || probe.State == "starting" || probe.State == "degraded" && (probe.ControlPlaneUnavailableOnly || localAccessOnly(probe.Health))
}

func localAccessOnly(codes []string) bool {
	return len(codes) > 0 && !slices.ContainsFunc(codes, func(code string) bool { return code != "local_access_unavailable" })
}

// daemonSettleWindow bounds how long pairing waits, after binding, for a daemon that is still starting
// to publish its first state. Binding does not wait for that (a slow control plane would fail a working
// pair), but without this wait the first command after `pb setup` or `pb pair` met a daemon that was
// still starting (C020, round 9: `pb doctor` right after setup said degraded, healthy seconds later).
const daemonSettleWindow = 60 * time.Second

// pairedMessage is what pairing prints once the daemon is bound: ready when it settled within
// daemonSettleWindow, otherwise that it is still starting and where to watch it.
func pairedMessage(ctx context.Context, probe func(context.Context) (localdaemon.UpdateProbe, error)) string {
	settleCtx, cancel := context.WithTimeout(ctx, daemonSettleWindow)
	defer cancel()
	if settled, ok := awaitBoundDaemonSettled(settleCtx, probe); ok {
		if settled.State == "degraded" && len(settled.HealthTitles) > 0 {
			return "Paperboat is paired, but its local service is degraded: " + strings.Join(settled.HealthTitles, "; ") + ". Paperboat retries it by itself; run `pb doctor` to follow it."
		}
		return pairedReadyMessage
	}
	return "Paperboat is paired; its local service is still starting. Run `pb status` to see when it is ready."
}

// awaitBoundDaemonSettled reports whether the bound daemon left "starting" (ready, or degraded with its
// own reason, which pb status and pb doctor show) before ctx ends, and what it settled on.
func awaitBoundDaemonSettled(ctx context.Context, probe func(context.Context) (localdaemon.UpdateProbe, error)) (localdaemon.UpdateProbe, bool) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := probe(ctx)
		if err == nil && state.Running && state.State != "" && state.State != "starting" {
			return state, true
		}
		select {
		case <-ctx.Done():
			return localdaemon.UpdateProbe{}, false
		case <-ticker.C:
		}
	}
}
