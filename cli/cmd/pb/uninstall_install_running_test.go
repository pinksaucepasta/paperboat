package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
)

// pb uninstall while another install, uninstall or update holds the install lock. A user's pb uninstall re-runs
// itself whole through sudo or UAC (adminclient.RerunExit carries the re-run's exit code back), so the administrator
// run is where it refuses: before paperboatd stops anything or a step runs, naming the other install, not as a
// half-done removal whose system runtime step failed. Not probed outside administrator runs: the lock is root's.
// Mutation that fails it: stopServiceForUninstall without refuseWhileAnInstallRuns.
func TestUninstallRefusesBeforeChangingAnythingWhileAnInstallRuns(t *testing.T) {
	originalDo, originalAdmin, originalUserMode := adminDo, processIsAdmin, userMode
	t.Cleanup(func() { adminDo, processIsAdmin, userMode = originalDo, originalAdmin, originalUserMode })
	asked := 0
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		asked++
		return adminapi.Response{OK: true}, nil
	}
	processIsAdmin, userMode = func() bool { return true }, func() bool { return false }
	release, err := installlock.Try() // TestMain's file
	if err != nil {
		t.Fatal(err)
	}
	err = stopServiceForUninstall(t.Context())
	if !errors.Is(err, installlock.ErrBusy) || asked != 0 || !strings.Contains(err.Error(), "Another Paperboat install, uninstall or update is running") {
		t.Fatalf("uninstall while an install runs: err %v, paperboatd asked %d times; want the refusal before anything", err, asked)
	}
	if message := commandFailureMessage(err, classifyCommandFailure(err)); !strings.Contains(message, "retry `pb uninstall`") {
		t.Fatalf("pb shows %q", message)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := stopServiceForUninstall(t.Context()); err != nil || asked != 1 {
		t.Fatalf("uninstall once the lock is free: err %v, paperboatd asked %d times", err, asked)
	}
}
