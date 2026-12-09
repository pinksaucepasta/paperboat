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
