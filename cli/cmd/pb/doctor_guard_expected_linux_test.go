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
	// The supervisor runs the guard in container mode, as root or not.
	if doctorGuardNotExpected() {
		t.Fatal("a container's guard is expected to answer")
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
