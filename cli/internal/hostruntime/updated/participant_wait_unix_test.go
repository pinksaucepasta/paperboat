//go:build linux || darwin

package updated

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

type sequencedParticipants struct {
	probes []UnixParticipantProbe // returned in order; the last repeats
	calls  int
}

func (s *sequencedParticipants) Probe(context.Context) (UnixParticipantProbe, error) {
	probe := s.probes[min(s.calls, len(s.probes)-1)]
	s.calls++
	return probe, nil
}
func (s *sequencedParticipants) Restart(context.Context) error { return nil }
func (s *sequencedParticipants) OpenConnections(context.Context) (liveconnections.Counts, error) {
	return liveconnections.Counts{}, nil
}

// Signed updates follow the same rule as supplied ones: a candidate daemon whose only problem is an
// unreachable server commits at once (update matrix S11, 2026-12-05); degraded for another reason fails once it lasted ParticipantSettle (a new
// daemon retries its failing steps itself; a first timeout under load is not a verdict). Recovery to the
// previous version keeps waiting on any failure.
func TestSignedUpdateCommitsWithoutTheServer(t *testing.T) {
	settle := ParticipantSettle
	// Wide enough that two 200 ms probes fit on a slow CI runner (macos-latest missed 300 ms once).
	ParticipantSettle = 700 * time.Millisecond
	t.Cleanup(func() { ParticipantSettle = settle })
	handoff := &unixActivationHandoff{Baseline: UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}, RequireInventory: true}
	waiting := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "degraded", ControlPlaneUnavailableOnly: true, Machines: 1}
	ready := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "ready", Machines: 1}
	local := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "degraded", Machines: 1}
	wait := func(probes []UnixParticipantProbe, candidate bool, deadline time.Duration) (time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), deadline)
		defer cancel()
		started := time.Now()
		err := (&unixParticipantReadiness{participants: &sequencedParticipants{probes: probes}, handoff: handoff}).waitReady(ctx, "2", candidate)
		return time.Since(started), err
	}
	if took, err := wait([]UnixParticipantProbe{waiting}, true, 2*time.Second); err != nil || took > 500*time.Millisecond {
		t.Fatalf("candidate offline from the server: err=%v after %v, want an immediate commit", err, took)
	}
	// Offline does not excuse an old updater or a lost machine cache.
	oldUpdater, lostCache := waiting, waiting
	oldUpdater.UpdaterVersion, lostCache.Machines = "1", 0
	for name, probe := range map[string]UnixParticipantProbe{"old updater": oldUpdater, "lost machine cache": lostCache} {
		if _, err := wait([]UnixParticipantProbe{probe}, true, 2*time.Second); err == nil {
			t.Fatalf("offline candidate with %s committed", name)
		}
	}
	if took, err := wait([]UnixParticipantProbe{local}, true, 2*time.Second); err == nil || took > 1500*time.Millisecond {
		t.Fatalf("locally degraded candidate: err=%v after %v, want a failure once the settle window passed", err, took)
	}
	if _, err := wait([]UnixParticipantProbe{local, local, ready}, true, 2*time.Second); err != nil {
		t.Fatalf("a candidate that recovers inside the settle window must commit: %v", err)
	}
	if _, err := wait([]UnixParticipantProbe{local, local, ready}, false, 2*time.Second); err != nil {
		t.Fatalf("recovery must keep waiting through a transient local degradation: %v", err)
	}
}

// The check after signed health uses the same settle as the one before it: a daemon briefly degraded
// while it reconciles with a restarted machine guard commits once ready (canary 2026-11-26 rolled back).
func TestValidateReadyToleratesTransientDegradedAfterHealth(t *testing.T) {
	settle := ParticipantSettle
	ParticipantSettle = 2 * time.Second
	t.Cleanup(func() { ParticipantSettle = settle })
	handoff := &unixActivationHandoff{Baseline: UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}, RequireInventory: true}
	ready := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "ready", Machines: 1}
	local := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "degraded", Machines: 1}
	readiness := &unixParticipantReadiness{participants: &sequencedParticipants{probes: []UnixParticipantProbe{ready, local, local, ready}}, handoff: handoff}
	validated := false
	err := readiness.validateReady(t.Context(), "2", 5*time.Second, func(context.Context) error { validated = true; return nil })
	if err != nil || !validated {
		t.Fatalf("transient degraded after signed health: validated=%v err=%v", validated, err)
	}
	stuck := &unixParticipantReadiness{participants: &sequencedParticipants{probes: []UnixParticipantProbe{ready, local}}, handoff: handoff}
	ParticipantSettle = 300 * time.Millisecond
	if err := stuck.validateReady(t.Context(), "2", 5*time.Second, func(context.Context) error { return nil }); !errors.Is(err, ErrParticipantReadiness) {
		t.Fatalf("daemon degraded past the settle window must still fail: %v", err)
	}
	// A daemon that never becomes ready again after health still fails, within two budgets.
	notRunning := UnixParticipantProbe{Running: false, Version: "2", UpdaterVersion: "2"}
	slow := &unixParticipantReadiness{participants: &sequencedParticipants{probes: []UnixParticipantProbe{notRunning, notRunning, ready, notRunning}}, handoff: handoff}
	started := time.Now()
	err = slow.validateReady(t.Context(), "2", 600*time.Millisecond, func(context.Context) error { return nil })
	if !errors.Is(err, ErrParticipantReadiness) || time.Since(started) > 1450*time.Millisecond {
		t.Fatalf("never-ready candidate: err=%v after %v, want a failure within two budgets", err, time.Since(started))
	}
	// A slow first start used most of a shared budget and left the post-health wait ~0 s: a healthy update that
	// settles again after health was rolled back. Each wait has its own budget.
	late := &unixParticipantReadiness{participants: &sequencedParticipants{probes: []UnixParticipantProbe{notRunning, notRunning, ready, notRunning, notRunning, ready}}, handoff: handoff}
	if err := late.validateReady(t.Context(), "2", 600*time.Millisecond, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("slow first start, then settling after health: %v", err)
	}
}

// A machine removed from its account waits for enrollment before and after the update; that is its
// ready state (smoke 2026-11-26: every update of a removed machine rolled back on daemon_state). A
// removed machine never accepts a worse state, and a ready machine never accepts awaiting_enrollment.
func TestRemovedMachineUpdatesWhileAwaitingEnrollment(t *testing.T) {
	awaiting := UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "awaiting_enrollment"}
	next := awaiting
	next.Version, next.UpdaterVersion = "2", "2"
	// Preflight (activation_unix.go) checks the baseline against itself before approving.
	if err := unixParticipantReady(awaiting, "1", awaiting, false); err != nil {
		t.Fatalf("preflight of a removed machine: %v", err)
	}
	if err := unixParticipantReady(next, "2", awaiting, false); err != nil {
		t.Fatalf("removed machine: %v", err)
	}
	worse := next
	worse.State = "degraded"
	if err := unixParticipantReady(worse, "2", awaiting, false); err == nil {
		t.Fatal("removed machine accepted a degraded daemon")
	}
	ready := awaiting
	ready.State = "ready"
	if err := unixParticipantReady(next, "2", ready, true); err == nil {
		t.Fatal("ready machine accepted awaiting_enrollment")
	}
}

// The machine guard restart of the native cutover leaves the previous daemon degraded until its next local-access
// retry, longer than ParticipantSettle: the wait before restarting it into the candidate keeps polling (update matrix
// S8/S10 P3 rolled back after ~30 s), and still fails once the recovery timeout ends.
func TestPreviousDaemonDegradedPastTheSettleWindowIsWaitedFor(t *testing.T) {
	settle := ParticipantSettle
	ParticipantSettle = 300 * time.Millisecond
	t.Cleanup(func() { ParticipantSettle = settle })
	handoff := &unixActivationHandoff{Baseline: UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}, RequireInventory: true}
	local := UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "degraded", Machines: 1}
	ready := UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}
	probes := []UnixParticipantProbe{local, local, local, local, local, local, ready} // ~1.2 s degraded at 200 ms per probe
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := (&unixParticipantReadiness{participants: &sequencedParticipants{probes: probes}, handoff: handoff}).waitPrevious(ctx, "1"); err != nil {
		t.Fatalf("previous daemon recovering after the settle window: %v", err)
	}
	stuckCtx, stuckCancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer stuckCancel()
	if err := (&unixParticipantReadiness{participants: &sequencedParticipants{probes: []UnixParticipantProbe{local}}, handoff: handoff}).waitPrevious(stuckCtx, "1"); !errors.Is(err, ErrParticipantReadiness) {
		t.Fatalf("previous daemon degraded until the timeout: %v, want a readiness failure", err)
	}
}

// hangingParticipants hangs its first probe until the caller gives up, then answers ready.
type hangingParticipants struct {
	sequencedParticipants
	hung bool
}

func (h *hangingParticipants) Probe(ctx context.Context) (UnixParticipantProbe, error) {
	if !h.hung {
		h.hung = true
		<-ctx.Done()
		return UnixParticipantProbe{}, ctx.Err()
	}
	return h.sequencedParticipants.Probe(ctx)
}

// One hung probe must not hold the whole readiness wait: it is bounded and the wait probes again (issue #141: a
// stuck probe child used the full RecoveryTimeout and rolled back a healthy automatic update).
func TestReadinessRetriesAHungProbe(t *testing.T) {
	bound := participantProbeTimeout
	participantProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { participantProbeTimeout = bound })
	ready := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "ready", Machines: 1}
	handoff := &unixActivationHandoff{Baseline: UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}, RequireInventory: true}
	for _, candidate := range []bool{true, false} {
		participants := &hangingParticipants{sequencedParticipants: sequencedParticipants{probes: []UnixParticipantProbe{ready}}}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		err := (&unixParticipantReadiness{participants: participants, handoff: handoff}).waitReady(ctx, "2", candidate)
		cancel()
		if err != nil || !participants.hung {
			t.Fatalf("candidate=%v: a hung first probe must be retried: err=%v hung=%v", candidate, err, participants.hung)
		}
	}
}

// Single observations (Stage's first probe, the baseline, recovery) also retry a hung probe within their window.
func TestSingleProbeRetriesAHungProbe(t *testing.T) {
	bound := participantProbeTimeout
	participantProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { participantProbeTimeout = bound })
	ready := UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "ready", Machines: 1}
	participants := &hangingParticipants{sequencedParticipants: sequencedParticipants{probes: []UnixParticipantProbe{ready}}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if probe, err := retryProbeParticipants(ctx, participants); err != nil || probe.State != "ready" || !participants.hung {
		t.Fatalf("a hung first probe must be retried: probe=%+v err=%v hung=%v", probe, err, participants.hung)
	}
}
