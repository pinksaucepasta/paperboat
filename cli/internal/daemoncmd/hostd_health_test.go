package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

func fakeHostd(dial func() error, ask func() (string, error)) hostdTarget {
	return hostdTarget{
		installed: func() bool { return true },
		dial:      func(context.Context) error { return dial() },
		ask:       func(context.Context) (string, error) { return ask() },
	}
}

func TestProbeHostdTellsNotRunningFromNotAnswering(t *testing.T) {
	refused := func() error { return errors.New("connect: connection refused") } // a stale socket file
	accepts := func() error { return nil }
	silent := func() (string, error) { return "", errors.New("timeout") }
	for _, test := range []struct {
		name   string
		target hostdTarget
		want   HostdHealth
	}{
		{"no installation", hostdTarget{installed: func() bool { return false }}, HostdHealth{}},
		{"stopped", fakeHostd(refused, silent), HostdHealth{Installed: true}},
		{"wedged", fakeHostd(accepts, silent), HostdHealth{Installed: true, Running: true}},
		{"serving", fakeHostd(accepts, func() (string, error) { return "2026.11.30.2", nil }), HostdHealth{Installed: true, Running: true, Answering: true, Version: "2026.11.30.2"}},
	} {
		if got := probeHostd(t.Context(), test.target, 10*time.Millisecond, time.Millisecond); got != test.want {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
		if test.want.Down() != (test.want.Installed && !test.want.Answering) {
			t.Errorf("%s: Down() = %v", test.name, test.want.Down())
		}
	}
}

// A hostd restart or hand-over refuses connections for a moment: it must not be reported as down when it answers
// inside the window.
func TestProbeHostdWaitsOutARestart(t *testing.T) {
	calls := 0
	restarting := fakeHostd(func() error {
		if calls++; calls < 4 {
			return errors.New("connect: connection refused")
		}
		return nil
	}, func() (string, error) { return "", nil })
	if got := probeHostd(t.Context(), restarting, time.Second, time.Millisecond); !got.Answering || calls != 4 {
		t.Fatalf("a restart inside the window reported %+v after %d dials", got, calls)
	}
}

// The probe stops waiting the moment its own context ends, not after the retry interval.
func TestProbeHostdWaitEndsWithTheContext(t *testing.T) {
	refused := fakeHostd(func() error { return errors.New("connect: connection refused") }, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	got := probeHostd(ctx, refused, time.Minute, 10*time.Second)
	if got.Answering || time.Since(started) > 2*time.Second {
		t.Fatalf("%+v after %v: the wait slept through its context", got, time.Since(started))
	}
}

// G-25: after a failed update hostd was dead and pb service status said "running".
func TestServiceStatusReportsTheHostService(t *testing.T) {
	serving := HostdHealth{Installed: true, Running: true, Answering: true, Version: "2026.11.30.2"}
	for _, test := range []struct {
		name              string
		state             localdaemon.ServiceState
		hostd             HostdHealth
		unchecked         bool
		status, fix, line string
		noSystemd         bool
	}{
		{name: "both up", state: localdaemon.ServiceState{Installed: true, Running: true}, hostd: serving, status: "running", line: "Host service:       running, answering (2026.11.30.2)"},
		{name: "host service dead", state: localdaemon.ServiceState{Installed: true, Running: true}, hostd: HostdHealth{Installed: true}, status: "degraded", fix: "pb doctor --repair", line: "Host service:       not running"},
		{name: "host service wedged", state: localdaemon.ServiceState{Installed: true, Running: true}, hostd: HostdHealth{Installed: true, Running: true}, status: "degraded", fix: "pb doctor --repair", line: "The host service does not answer"},
		{name: "background service down", state: localdaemon.ServiceState{Installed: true}, hostd: serving, status: "degraded", fix: "pb service restart", line: "The background service is not running."},
		{name: "background service gone", state: localdaemon.ServiceState{}, hostd: serving, status: "degraded", fix: "pb doctor --repair", line: "The background service is not installed."},
		{name: "both down", state: localdaemon.ServiceState{Installed: true}, hostd: HostdHealth{Installed: true}, status: "stopped", fix: "pb doctor --repair", line: "The background service is not running and the host service is not running"},
		{name: "no host service here", state: localdaemon.ServiceState{Installed: true, Running: true}, status: "running", line: "Host service:       not installed on this computer"},
		{name: "no host service, stopped", state: localdaemon.ServiceState{Installed: true}, status: "stopped", fix: "pb service restart"},
		{name: "nothing installed", state: localdaemon.ServiceState{}, status: "not-installed", fix: "pb service install"},
		{name: "nothing installed, no systemd", state: localdaemon.ServiceState{}, status: "not-installed", fix: "pb daemon start", noSystemd: true},
		{name: "unchecked", state: localdaemon.ServiceState{Installed: true, Running: true}, unchecked: true, status: "unknown", fix: "pb doctor --repair", line: "Host service:       not checked"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls []string
			stubServiceLifecycle(t, &calls)
			stubDaemonStatus(t)
			originalNoSystemd := hostruntimecmd.NoSystemd
			t.Cleanup(func() { hostruntimecmd.NoSystemd = originalNoSystemd })
			hostruntimecmd.NoSystemd = func() bool { return test.noSystemd }
			inspectDaemonService = func(context.Context, string) (localdaemon.ServiceState, error) { return test.state, nil }
			ownerStoppedNow = func(context.Context) bool { return false }
			probeHostdNow = func(context.Context) (HostdHealth, error) {
				if test.unchecked {
					return HostdHealth{}, errors.New("no layout")
				}
				return test.hostd, nil
			}
			out, err := runServiceCommand(t, "status", "--json")
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Data struct {
					Status, Daemon, Fix, Problem string
					Hostd                        *HostdHealth
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(out), &envelope); err != nil {
				t.Fatalf("%q: %v", out, err)
			}
			got := envelope.Data
			if got.Status != test.status || got.Fix != test.fix || (got.Problem == "") != (test.fix == "") {
				t.Fatalf("status=%q fix=%q problem=%q, want %q %q", got.Status, got.Fix, got.Problem, test.status, test.fix)
			}
			if test.unchecked != (got.Hostd == nil) || got.Hostd != nil && *got.Hostd != test.hostd {
				t.Fatalf("hostd = %+v, want %+v", got.Hostd, test.hostd)
			}
			text, err := runServiceCommand(t, "status")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(text, "Paperboat service status: "+test.status+"\n") || !strings.Contains(text, test.line) {
				t.Fatalf("output:\n%s", text)
			}
			if strings.Count(text, "→ fix:") != min(len(got.Problem), 1) {
				t.Fatalf("one fix per problem:\n%s", text)
			}
		})
	}
}
