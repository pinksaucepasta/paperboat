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
	if !doctorGuardNotExpected() {
		t.Fatal("a foreground supervisor child expects no machine guard")
	}
}

func TestDoctorGuardExpectedOnceInstalled(t *testing.T) {
	t.Setenv(usermode.Env, "")
	defer func(previous string) { guardUnitPath = previous }(guardUnitPath)
	guardUnitPath = filepath.Join(t.TempDir(), "paperboat-machineguard.service")
	if err := os.WriteFile(guardUnitPath, []byte("unit"), 0o644); err != nil {
		t.Fatal(err)
	}
	if doctorGuardNotExpected() {
		t.Fatal("an installed guard unit is expected to answer")
	}
}
