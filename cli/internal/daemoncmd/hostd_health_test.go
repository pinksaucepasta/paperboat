package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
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

// pb doctor and pb service status read hostd's health from paperboatd on every OS. Linux and macOS probed the
// pre-one-service hostd binary and socket, so an installed machine was "no host service" and a down host never showed.
func TestProbeHostdReadsPaperboatdStatus(t *testing.T) {
	base := t.TempDir()
	// statedir.SetBaseForTest was deleted; the live test seam is
	// localtestroot.Root(), which statedir.Base()/RunDir() honour in test binaries.
	t.Setenv(localtestroot.EnvName, base)
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.InstallFile(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := adminCall
	t.Cleanup(func() { adminCall = original })
	for _, test := range []struct {
		name   string
		status adminapi.Status
		want   HostdHealth
	}{
		{"ready", adminapi.Status{HostRunning: true, HostReady: true, Version: "2026.12.11.1"}, HostdHealth{Installed: true, Running: true, Answering: true, Version: "2026.12.11.1"}},
		{"starting", adminapi.Status{HostRunning: true}, HostdHealth{Installed: true, Running: true}},
		{"host child down", adminapi.Status{}, HostdHealth{Installed: true}},
	} {
		result, err := json.Marshal(test.status)
		if err != nil {
			t.Fatal(err)
		}
		adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{OK: true, Result: result}, nil
		}
		target, err := installedHostdTarget()
		if err != nil {
			t.Fatal(err)
		}
		if got := probeHostd(t.Context(), target, 0, time.Millisecond); got != test.want {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
	}
}
