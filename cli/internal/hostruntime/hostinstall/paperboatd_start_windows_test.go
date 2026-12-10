//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// pb service start against a service SCM reports Running or StartPending waits until paperboatd answers without
// starting it again (paperboatd restarting after an update or a crash has no pipe yet); a stopped one is started
// first, a start racing another starter is fine, and a wait that runs out is returned. Unelevated: no SCM is touched.
// Guard: before the fix a Running service returned nil at once without waiting, so the "Running" case saw waits=0.
func TestStartAndWaitWaitsForARunningServiceToAnswer(t *testing.T) {
	noAnswer := errors.New("the Paperboat service did not answer; run `pb doctor`")
	for _, test := range []struct {
		name     string
		state    svc.State
		startErr error
		waitErr  error
		starts   int
	}{
		{name: "Running", state: svc.Running},
		{name: "StartPending", state: svc.StartPending},
		{name: "Stopped", state: svc.Stopped, starts: 1},
		{name: "Stopped, another starter won", state: svc.Stopped, startErr: windows.ERROR_SERVICE_ALREADY_RUNNING, starts: 1},
		{name: "Running, never answers", state: svc.Running, waitErr: noAnswer},
	} {
		starts, waits := 0, 0
		start := func() error { starts++; return test.startErr }
		answers := func(context.Context) error {
			if starts != test.starts {
				t.Fatalf("%s: waited before starting", test.name)
			}
			waits++
			return test.waitErr
		}
		if err := startAndWait(t.Context(), test.state, start, answers); !errors.Is(err, test.waitErr) || starts != test.starts || waits != 1 {
			t.Fatalf("%s: err=%v starts=%d waits=%d", test.name, err, starts, waits)
		}
	}
	start := func() error { return windows.ERROR_ACCESS_DENIED }
	answers := func(context.Context) error { t.Fatal("waited after a failed start"); return nil }
	if err := startAndWait(t.Context(), svc.Stopped, start, answers); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("failed start: err=%v", err)
	}
}
