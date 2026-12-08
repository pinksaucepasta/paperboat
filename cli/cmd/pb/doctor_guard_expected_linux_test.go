//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func TestDoctorGuardNotExpectedUnderTheForegroundSupervisor(t *testing.T) {
	t.Setenv(usermode.Env, "1")
	// As root the supervisor runs the guard in container mode; a non-root container (unsupported) has none.
	if got, want := doctorGuardNotExpected(), os.Geteuid() != 0; got != want {
		t.Fatalf("doctorGuardNotExpected() = %v, want %v for euid %d", got, want, os.Geteuid())
	}
}

func TestDoctorGuardExpectedOnceInstalled(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Setenv("HOME", t.TempDir()) // no supervisor lock from this machine's own pb daemon --foreground
	t.Setenv("XDG_STATE_HOME", "")
	defer func(previous string) { guardUnitPath = previous }(guardUnitPath)
	guardUnitPath = filepath.Join(t.TempDir(), "paperboat-machineguard.service")
	if err := os.WriteFile(guardUnitPath, []byte("unit"), 0o644); err != nil {
		t.Fatal(err)
	}
	if doctorGuardNotExpected() {
		t.Fatal("an installed guard unit is expected to answer")
	}
}
