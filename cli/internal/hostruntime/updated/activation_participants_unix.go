//go:build darwin || linux

package updated

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

// applyPrepared lets the native transaction validate the per-user routing
// daemon as well as hostd/updater. Terminal owners retain independent lifetimes.
func (s *Service) applyPrepared(ctx context.Context, candidate workerupdate.PreparedActivation) (installsource.Source, error) {
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil {
		return installsource.Source{}, err
	}
	if handoff == nil || candidate.Validate == nil || s.config.LoadInstalledSource == nil {
		return installsource.Source{}, ErrInvalidConfig
	}
	prepare := candidate.Prepare
	if prepare == nil {
		return installsource.Source{}, ErrInvalidConfig
	}
	routingTouched := false
	readiness := &unixParticipantReadiness{participants: s.config.Participants, handoff: handoff}
	timeout := handoff.RecoveryTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	// Planned handover: before the native cutover restarts the machine guard, the running routing daemon is
	// stopped gracefully (its forwards finish, bounded; it exits 0) with its vaults held, instead of being left
	// degraded on a restarting guard (broken_pipe, then a reconcile error and on pb-canary-us an exit 1, canaries
	// 2026-12-07). Stage starts it on the candidate. Every exit starts it, whatever happened in between.
	var handover UnixDaemonHandover
	defer func() {
		if handover != nil {
			_ = handover.Start(context.WithoutCancel(ctx))
		}
	}()
	candidate.Drain = func(drainCtx context.Context) {
		drainer, ok := s.config.Participants.(UnixParticipantDrainer)
		if !ok {
			return
		}
		probeCtx, cancelProbe := context.WithTimeout(drainCtx, timeout)
		probe, err := retryProbeParticipants(probeCtx, s.config.Participants)
		cancelProbe()
		if err != nil || !probe.Running {
			return // Stage judges a daemon it cannot see, as before
		}
		drained, err := drainer.Drain(drainCtx)
		if err != nil || drained == nil {
			return
		}
		handover = drained
		handoff.Baseline.Running = true
		if probe.State == "ready" || probe.Machines > 0 {
			handoff.RequireInventory = true
		}
	}
	candidate.Stage = func(prepareCtx context.Context) error {
		if handover != nil {
			// The previous daemon stopped before the guard restart: nothing to wait for, start it on the candidate.
			if err := writeUnixHandoff(s.config.StateRoot, handoff); err != nil {
				return err
			}
			routingTouched = true
			if err := handover.Start(prepareCtx); err != nil {
				return participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, err))
			}
			return nil
		}
		// The first observation follows the machine guard's restart, when one probe can hang: retry it within the
		// same window instead of rolling back on one attempt (issue #141).
		probeCtx, cancelProbe := context.WithTimeout(prepareCtx, timeout)
		probe, err := retryProbeParticipants(probeCtx, s.config.Participants)
		cancelProbe()
		if err != nil {
			return participantFailure("probe", errors.Join(ErrParticipantReadiness, err))
		}
		if probe.Running {
			handoff.Baseline.Running = true
		}
		if probe.State == "ready" || probe.Machines > 0 {
			handoff.RequireInventory = true
		}
		readyCtx, cancel := context.WithTimeout(prepareCtx, timeout)
		err = readiness.waitPrevious(readyCtx, handoff.Previous.Version)
		cancel()
		if err != nil {
			return err
		}
		if err := writeUnixHandoff(s.config.StateRoot, handoff); err != nil {
			return err
		}
		if handoff.Baseline.Running {
			routingTouched = true
			if err := s.config.Participants.Restart(prepareCtx); err != nil {
				return participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, err))
			}
		}
		return nil
	}
	candidate.Prepare = prepare
	validate := candidate.Validate
	candidate.Validate = func(validateCtx context.Context) error {
		if handoff.Baseline.Running {
			routingTouched = true
			// A retry after Source commit can already have the exact routing daemon.
			probe, probeErr := probeParticipants(validateCtx, s.config.Participants)
			if probeErr != nil || !probe.Running || probe.Version != candidate.Source.Version {
				if err := s.config.Participants.Restart(validateCtx); err != nil {
					return participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, err))
				}
			}
		}
		return readiness.validateReady(validateCtx, candidate.Source.Version, timeout, validate)
	}
	committed, err := s.config.ApplyPrepared(ctx, candidate)
	if err == nil {
		return committed, nil
	}
	if errors.Is(err, service.ErrLifecycleUncertain) {
		return installsource.Source{}, errors.Join(err, workerupdate.ErrBlocked)
	}
	startedRestored := false
	if handover != nil && !routingTouched {
		// Failed between the drain and Stage: the native owner restored the baseline, so starting the drained
		// daemon runs it; the restart below is then unnecessary.
		routingTouched, startedRestored = true, true
		if startErr := handover.Start(context.WithoutCancel(ctx)); startErr != nil {
			err = errors.Join(err, participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, startErr)))
		}
	}
	// The native owner must have restored and re-authorized the exact baseline
	// before a user daemon can restart against it. Pending recovery fails closed.
	source, sourceErr := s.config.LoadInstalledSource()
	if sourceErr != nil || source.Version != handoff.Previous.Version || source.SHA256 != handoff.Previous.SHA256 || source.Length != handoff.Previous.Length {
		return installsource.Source{}, errors.Join(err, sourceErr, workerupdate.ErrBlocked)
	}
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if verifyErr := source.Verify(s.config.Binary); verifyErr != nil {
		return installsource.Source{}, errors.Join(err, verifyErr, workerupdate.ErrBlocked)
	}
	if !routingTouched {
		return source, err
	}
	var restartErr error
	if !startedRestored {
		restartErr = s.config.Participants.Restart(recoveryCtx)
	}
	if restartErr != nil {
		return installsource.Source{}, errors.Join(err, participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, restartErr)))
	}
	if readinessErr := readiness.waitReady(recoveryCtx, source.Version, false); readinessErr != nil {
		return installsource.Source{}, errors.Join(err, readinessErr)
	}
	return source, err
}

// recoverPrepared runs the native recovery of an installation interrupted before its commit. When
// that restored the previous version, the routing daemon restarts on it, as after a rolled-back
// attempt, before the attempt ends.
func (s *Service) recoverPrepared(ctx context.Context) (installsource.Source, error) {
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil {
		return installsource.Source{}, err
	}
	if handoff == nil {
		return installsource.Source{}, ErrInvalidConfig
	}
	committed, err := s.config.RecoverPrepared(ctx)
	if err != nil {
		return installsource.Source{}, err
	}
	previous := handoff.Previous
	if committed.Version != previous.Version || committed.SHA256 != previous.SHA256 || committed.Length != previous.Length {
		return committed, nil
	}
	timeout := handoff.RecoveryTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if handoff.Baseline.Running {
		if err := s.config.Participants.Restart(recoveryCtx); err != nil {
			return installsource.Source{}, participantFailure("restart_daemon", errors.Join(ErrParticipantReadiness, err))
		}
	}
	readiness := &unixParticipantReadiness{participants: s.config.Participants, handoff: handoff}
	if err := readiness.waitReady(recoveryCtx, committed.Version, false); err != nil {
		return installsource.Source{}, err
	}
	return committed, nil
}

// resolveUnixPreparedRelease keeps ordinary queued approval pinned to the current
// candidate; only protected native progress permits resuming its original bytes.

// waitPrevious waits for the previous daemon before it is restarted into the candidate. The native cutover has just
// restarted the machine guard, so the old daemon is degraded (broken_pipe, then not_found) until its next local-access
// retry, which can come after ParticipantSettle (update matrix S8/S10 P3, 2026-12-07: ~33 s; canary-b 2026-11-26 .9 to
// .10 rolled back here). The candidate's settle rule judges a new daemon; the old one is not on trial, so this keeps
// polling until it is ready or the recovery timeout ends.
func (g *unixParticipantReadiness) waitPrevious(ctx context.Context, version string) error {
	return g.waitReady(ctx, version, false)
}

// validateReady waits for the candidate daemon, runs the signed health check, then waits again with the
// same settle rules: the daemon may still be reconciling with a just-restarted machine guard, and a
// single exact-"ready" probe there rolled back healthy updates (canary 2026-11-26, daemon_state).
func (g *unixParticipantReadiness) validateReady(ctx context.Context, version string, timeout time.Duration, validate func(context.Context) error) error {
	// Each wait gets the full RecoveryTimeout: a shared budget left the second one ~0 s on a slow first start and
	// rolled back a healthy update. Signed health has its own window, so the total stays bounded.
	wait := func() error {
		readyCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return g.waitReady(readyCtx, version, true)
	}
	if err := wait(); err != nil {
		return err
	}
	if err := validate(ctx); err != nil {
		return err
	}
	return wait()
}
