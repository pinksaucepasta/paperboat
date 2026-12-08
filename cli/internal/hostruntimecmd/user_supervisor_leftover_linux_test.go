package hostruntimecmd

import (
	"context"
	"testing"
)

// A supervisor started without a unit (a terminal, an entrypoint, pb daemon start) leaves its hostd token and sshd
// keys; uninstall and reset remove them unless that supervisor still runs.
func TestRemoveUserSupervisorPurgesAUnitlessSupervisorsState(t *testing.T) {
	originalNoSystemd, originalRunning, originalPurge := NoSystemd, supervisorStillRunning, purgeLeftoverForeground
	t.Cleanup(func() {
		NoSystemd, supervisorStillRunning, purgeLeftoverForeground = originalNoSystemd, originalRunning, originalPurge
	})
	home := t.TempDir()
	environ := func(key string) string {
		if key == "HOME" {
			return home
		}
		return ""
	}
	purged := 0
	purgeLeftoverForeground = func() error { purged++; return nil }
	NoSystemd = func() bool { return true }
	running := false
	supervisorStillRunning = func() bool { return running }
	if _, err := userSupervisorPath(environ); err != nil {
		t.Fatal(err)
	}
	if err := removeUserSupervisor(context.Background(), environ); err != nil || purged != 1 {
		t.Fatalf("unit-less leftover: purged %d, err %v", purged, err)
	}
	running = true
	if err := removeUserSupervisor(context.Background(), environ); err != nil || purged != 1 {
		t.Fatalf("a running supervisor's state was purged (%d), err %v", purged, err)
	}
	running = false
	NoSystemd = func() bool { return false }
	if err := removeUserSupervisor(context.Background(), environ); err != nil || purged != 1 {
		t.Fatalf("purged with systemd (%d), err %v", purged, err)
	}
}
