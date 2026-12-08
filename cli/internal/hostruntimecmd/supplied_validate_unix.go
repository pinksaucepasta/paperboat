//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

var suppliedUpdateReadyTimeout = 60 * time.Second

// suppliedUpdateValidator proves the user's daemon healthy on the new version before a supplied
// installation is committed, as signed updates do. The daemon is restarted on the new executable and
// must report that version (and be ready, unless it was already unhealthy before for a local reason). A
// machine without a running user daemon has nothing to prove. Its baseline is taken now, before anything
// changes.
func suppliedUpdateValidator(ctx context.Context, request hostinstall.Request) (drain func(context.Context), stage, validate, recover func(context.Context) error) {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		return nil, nil, nil, nil
	}
	participants, err := newUnixUpdateParticipants(layout.Binary, request.UID, request.GID)
	if err != nil {
		return nil, nil, nil, nil
	}
	baseline, baselineErr := participants.Probe(ctx)
	if baselineErr != nil || !baseline.Running {
		return nil, nil, nil, nil
	}
	return daemonValidation(participants, request.Source.Version, baseline)
}

// The routing daemon starts on the promoted binary while hostd still serves.
// Validation only waits for complete candidate readiness. If any later step
// fails, native rollback restores the binary before recover restarts the daemon.
func daemonValidation(participants updated.UnixParticipants, version string, baseline updated.UnixParticipantProbe) (drain func(context.Context), stage, validate, recover func(context.Context) error) {
	restarted := false
	// A drained daemon (planned handover before the guard restarts) is started, not restarted: it is stopped.
	var handover updated.UnixDaemonHandover
	staged := false
	drain = func(ctx context.Context) {
		drainer, ok := participants.(updated.UnixParticipantDrainer)
		if !ok {
			return
		}
		// A failed drain leaves the daemon running; the stage below restarts it as before.
		if drained, err := drainer.Drain(ctx); err == nil && drained != nil {
			handover, restarted = drained, true
		}
	}
	stage = func(ctx context.Context) error {
		restarted, staged = true, true
		if handover != nil {
			if err := handover.Start(ctx); err != nil {
				return errors.Join(errors.New("the user's Paperboat daemon could not be started on the new version"), err)
			}
			return nil
		}
		if err := participants.Restart(ctx); err != nil {
			return errors.Join(errors.New("the user's Paperboat daemon could not be restarted on the new version"), err)
		}
		return nil
	}
	validate = func(ctx context.Context) error {
		return awaitDaemon(ctx, participants, version, baseline)
	}
	recover = func(ctx context.Context) error {
		if !restarted {
			return nil
		}
		restartCtx, cancel := context.WithTimeout(ctx, suppliedUpdateReadyTimeout)
		defer cancel()
		if handover != nil && !staged {
			// The attempt failed between the drain and its stage: the daemon is stopped, and starting it runs the
			// restored binary. Once staged (started on the candidate) it is restarted onto the restored one below.
			if err := handover.Start(restartCtx); err != nil {
				return errors.Join(errors.New("the user's Paperboat daemon could not be started on the restored version; run pb doctor"), err)
			}
			return nil
		}
		if err := participants.Restart(restartCtx); err != nil {
			return errors.Join(errors.New("the user's Paperboat daemon could not be restarted on the restored version; run pb doctor"), err)
		}
		return nil
	}
	return drain, stage, validate, recover
}

// degradedSteps names what the daemon reported failing, e.g. local machine access, for the rollback message.
func degradedSteps(codes []string) string {
	if len(codes) == 0 {
		return "no health item reported"
	}
	return strings.ReplaceAll(strings.Join(codes, ", "), "_", " ")
}

func awaitDaemon(ctx context.Context, participants updated.UnixParticipants, version string, baseline updated.UnixParticipantProbe) error {
	if version == "" {
		// Waiting for a daemon to report no version can only time out and roll back a good update.
		return errors.New("the version being installed is unknown, so the new daemon cannot be validated")
	}
	readyCtx, cancel := context.WithTimeout(ctx, suppliedUpdateReadyTimeout)
	defer cancel()
	requireInventory := baseline.Machines > 0 || baseline.State == "ready"
	var last error
	var settle updated.DegradedSettle
	wait := updated.ParticipantNotReady
	delay := 250 * time.Millisecond
	for {
		probe, err := participants.Probe(readyCtx)
		if err == nil {
			// The rule is shared with signed updates; an unreachable server alone counts as ready (S11).
			if wait, last = updated.ClassifyParticipant(probe, version, baseline, requireInventory); wait == updated.ParticipantReadyNow {
				return nil
			} else if wait = settle.Wait(wait, time.Now()); wait == updated.ParticipantDegradedLocally {
				return errors.Join(fmt.Errorf("the user's Paperboat daemon came up degraded on the new version (%s)", degradedSteps(probe.Health)), last)
			}
		} else {
			wait, last = updated.ParticipantNotReady, err
		}
		select {
		case <-readyCtx.Done():
			return errors.Join(errors.New("the user's Paperboat daemon did not become ready on the new version"), last, readyCtx.Err())
		case <-time.After(delay):
		}
		delay = min(2*delay, 2*time.Second)
	}
}
