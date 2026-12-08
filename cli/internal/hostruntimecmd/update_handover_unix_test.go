//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

type drainingParticipants struct {
	scriptedParticipants
	drains, starts int
	drainErr       error
}

type recordedHandover struct{ p *drainingParticipants }

func (h recordedHandover) Start(context.Context) error { h.p.starts++; return nil }

func (d *drainingParticipants) Drain(context.Context) (updated.UnixDaemonHandover, error) {
	d.drains++
	if d.drainErr != nil {
		return nil, d.drainErr
	}
	return recordedHandover{p: d}, nil
}

// Planned handover (canaries 2026-12-07): before the guard restarts the old daemon is drained (stopped
// gracefully, exit 0, nothing reported); the stage then starts it on the new binary instead of restarting a
// daemon left degraded on the restarted guard.
func TestSuppliedUpdateDrainsTheDaemonBeforeTheGuardRestart(t *testing.T) {
	previous := suppliedUpdateReadyTimeout
	suppliedUpdateReadyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { suppliedUpdateReadyTimeout = previous })
	baseline := updated.UnixParticipantProbe{Running: true, Version: "1", UpdaterVersion: "1", State: "ready", Machines: 1}
	ready := updated.UnixParticipantProbe{Running: true, Version: "2", UpdaterVersion: "2", State: "ready", Machines: 1}

	p := &drainingParticipants{scriptedParticipants: scriptedParticipants{probes: []updated.UnixParticipantProbe{ready}}}
	drain, stage, validate, _ := daemonValidation(p, "2", baseline)
	drain(t.Context())
	if err := stage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.drains != 1 || p.starts != 1 || p.restarts != 0 {
		t.Fatalf("drains=%d starts=%d restarts=%d, want the drained daemon started once and never restarted", p.drains, p.starts, p.restarts)
	}

	// Failed between the drain and the stage: the stopped daemon is started (on the restored binary), once.
	p = &drainingParticipants{scriptedParticipants: scriptedParticipants{probes: []updated.UnixParticipantProbe{ready}}}
	drain, _, _, recover := daemonValidation(p, "2", baseline)
	drain(t.Context())
	if err := recover(t.Context()); err != nil || p.starts != 1 || p.restarts != 0 {
		t.Fatalf("recover before stage: err=%v starts=%d restarts=%d, want one start", err, p.starts, p.restarts)
	}

	// A drain that fails leaves the daemon running: the update restarts it as before.
	p = &drainingParticipants{scriptedParticipants: scriptedParticipants{probes: []updated.UnixParticipantProbe{ready}}, drainErr: errors.New("holder did not answer")}
	drain, stage, _, _ = daemonValidation(p, "2", baseline)
	drain(t.Context())
	if err := stage(t.Context()); err != nil || p.starts != 0 || p.restarts != 1 {
		t.Fatalf("failed drain: err=%v starts=%d restarts=%d, want the old restart", err, p.starts, p.restarts)
	}
}

// The root side stops and starts the daemon's unit around a custody holder; it does nothing without root on
// systemd or when the unit is not running.
func TestDrainSkipsWithoutAHandoverPlatform(t *testing.T) {
	supported, systemctl := handoverSupported, handoverSystemctl
	t.Cleanup(func() { handoverSupported, handoverSystemctl = supported, systemctl })
	var calls [][]string
	handoverSystemctl = func(_ context.Context, args ...string) error {
		calls = append(calls, args)
		return errors.New("inactive")
	}
	handoverSupported = func() bool { return false }
	p := &unixUpdateParticipants{binary: "/usr/local/bin/pb"}
	if h, err := p.Drain(t.Context()); h != nil || err != nil || len(calls) != 0 {
		t.Fatalf("unsupported platform: handover=%v err=%v calls=%v", h, err, calls)
	}
	handoverSupported = func() bool { return true }
	if h, err := p.Drain(t.Context()); h != nil || err != nil || len(calls) != 1 || calls[0][0] != "is-active" {
		t.Fatalf("inactive daemon: handover=%v err=%v calls=%v, want only the is-active check", h, err, calls)
	}
}
