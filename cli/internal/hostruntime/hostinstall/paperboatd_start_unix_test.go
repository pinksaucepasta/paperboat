//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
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
