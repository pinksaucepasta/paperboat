package machineguard

import (
	"context"
	"testing"
)

// golden G-07 root container (no systemd): the guard purge failed on systemctl and failed the uninstall.
func TestGuardPurgeCommandsNeedNoSystemdWhereThereIsNone(t *testing.T) {
	previous := systemdBooted
	systemdBooted = func() bool { return false }
	t.Cleanup(func() { systemdBooted = previous })
	if err := runGuardPurgeCommand(context.Background(), "/nonexistent/systemctl", "disable", "--now", "paperboat-machineguard.service"); err != nil {
		t.Fatalf("systemctl without systemd: %v", err)
	}
	if err := runGuardPurgeCommand(context.Background(), "/nonexistent/other-tool"); err == nil {
		t.Fatal("other commands still run and fail")
	}
}

func TestGuardUninstallCommandsNeedNoSystemdWhereThereIsNone(t *testing.T) {
	previous := systemdBooted
	systemdBooted = func() bool { return false }
	t.Cleanup(func() { systemdBooted = previous })
	if _, err := uninstallGuardCommand(context.Background(), "systemctl", "stop", "paperboat-machineguard.service"); err != nil {
		t.Fatalf("systemctl without systemd: %v", err)
	}
}
