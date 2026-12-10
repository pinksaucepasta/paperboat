//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// pb doctor --repair after systemctl stop or launchctl bootout (P-14): the installed, stopped unit is started as
// install starts it; a running or missing one is not, starting needs root, and without systemd (a container) nothing
// is asked of a service manager.
func TestStartStoppedServiceStartsOnlyAStoppedInstalledUnit(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		h, commands := testHost(t, platform)
		h.managedUnit = platform == "linux"
		running := false
		run := h.run
		h.run = func(ctx context.Context, name string, args ...string) error {
			if (args[0] == "is-active" || args[0] == "print") && !running {
				return errors.New("inactive")
			}
			return run(ctx, name, args...)
		}
		ctx := context.Background()
		if err := h.startStopped(ctx, 0); !errors.Is(err, ErrNotInstalled) || len(*commands) != 0 {
			t.Fatalf("%s missing unit: err=%v commands=%q", platform, err, *commands)
		}
		if err := os.WriteFile(h.unitPath, h.unitText(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := h.startStopped(ctx, 1000); !errors.Is(err, ErrNotPrivileged) || len(*commands) != 0 {
			t.Fatalf("%s not root: err=%v commands=%q", platform, err, *commands)
		}
		if err := h.startStopped(ctx, 0); err != nil || !strings.Contains(strings.Join(*commands, "|"), map[string]string{
			"linux": "systemctl restart paperboatd.service", "darwin": "/bin/launchctl bootstrap system " + h.unitPath}[platform]) {
			t.Fatalf("%s stopped unit: err=%v commands=%q", platform, err, *commands)
		}
		*commands, running = nil, true
		if err := h.startStopped(ctx, 0); err != nil || len(*commands) != 1 {
			t.Fatalf("%s running unit: err=%v commands=%q", platform, err, *commands)
		}
		if platform == "linux" {
			*commands, running, h.managedUnit = nil, false, false
			if err := h.startStopped(ctx, 0); err != nil || len(*commands) != 0 {
				t.Fatalf("container: err=%v commands=%q", err, *commands)
			}
		}
	}
}

// A unit the service manager reports up while paperboatd restarts (after an update or a crash; launchd keeps the job
// loaded) is waited for until paperboatd answers, without starting anything and without root; one that never answers
// fails within readyWait and names pb doctor.
// Guard: before the fix startStopped returned nil at once for a running unit, so pb service start asked a closed
// socket again and failed ("ready" was never called).
func TestStartStoppedServiceWaitsForARunningUnitToAnswer(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		h, commands := testHost(t, platform)
		h.managedUnit = platform == "linux"
		if err := os.WriteFile(h.unitPath, h.unitText(), 0o644); err != nil {
			t.Fatal(err)
		}
		asks := 0
		h.ready = func(context.Context) error {
			if asks++; asks <= 3 {
				return errors.New("dial unix paperboatd admin socket: connection refused")
			}
			return nil
		}
		h.readyWait = 30 * time.Second
		if err := h.startStopped(t.Context(), 1000); err != nil || asks != 4 || len(*commands) != 1 {
			t.Fatalf("%s running unit, paperboatd restarting: err=%v asks=%d commands=%q", platform, err, asks, *commands)
		}
		h.ready = func(context.Context) error { return errors.New("connection refused") }
		h.readyWait = 300 * time.Millisecond
		if err := h.startStopped(t.Context(), 1000); err == nil || !strings.Contains(err.Error(), "pb doctor") {
			t.Fatalf("%s running unit, paperboatd never answers: err=%v", platform, err)
		}
	}
}
