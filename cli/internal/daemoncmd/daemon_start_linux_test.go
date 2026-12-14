//go:build linux

package daemoncmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

func TestIsForegroundDaemonCmdline(t *testing.T) {
	for cmdline, want := range map[string]bool{
		"pb\x00daemon\x00--foreground\x00":                                  true,
		"/usr/local/bin/pb\x00--config\x00/c\x00daemon\x00--foreground\x00": true,
		"pb\x00daemon\x00start\x00":                                         false,
		"pb\x00env\x00run\x00--\x00daemon\x00--foreground\x00":              false,
		"node\x00daemon\x00--foreground\x00":                                false,
	} {
		if got := isForegroundDaemonCmdline([]byte(cmdline)); got != want {
			t.Fatalf("%q: %v", cmdline, got)
		}
	}
}

// PB_RECIPE in a container: pb daemon start pairs from the recipe first (it was never refused, and before it paired
// nothing for root); without a recipe it only starts the daemon.
func TestSpawnDetachedPairsFromRecipe(t *testing.T) {
	old := pairFromRecipe
	t.Cleanup(func() { pairFromRecipe = old })
	paired := false
	pairFromRecipe = func(*cobra.Command, string) error { paired = true; return errors.New("stop here") }
	t.Setenv("PB_RECIPE", "pbr_k7f3q9xa2m_x")
	if err := spawnDetached(&cobra.Command{}, "", "/dev/null"); !paired || err == nil || !strings.Contains(err.Error(), "PB_RECIPE") {
		t.Fatalf("recipe start: paired=%v err=%v", paired, err)
	}
}

// Only the caller's own supervisor counts as running: another uid's `pb daemon --foreground` is not (review).
func TestForegroundDaemonRunningCountsOnlyThisUser(t *testing.T) {
	proc := t.TempDir()
	dir := filepath.Join(proc, "4242")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte("pb\x00daemon\x00--foreground\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !foregroundDaemonRunning(proc, 1, os.Geteuid()) {
		t.Fatal("this user's supervisor was not seen")
	}
	if foregroundDaemonRunning(proc, 1, os.Geteuid()+1) {
		t.Fatal("another uid's supervisor counted as running")
	}
}

// G-07: pb daemon start in a container starts paperboatd and is done once its admin socket answers; nothing else is
// started beside it (the old per-user daemon install failed with ErrSystemServiceMissing after "daemon is running").
func TestStartContainerSupervisorWaitsForTheAdminSocket(t *testing.T) {
	originalCall, originalPoll, originalWait := adminCall, containerSupervisorPoll, containerSupervisorWait
	t.Cleanup(func() {
		adminCall, containerSupervisorPoll, containerSupervisorWait = originalCall, originalPoll, originalWait
	})
	containerSupervisorPoll = time.Millisecond
	spawned, polls := 0, 0
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		if polls++; polls < 3 {
			return adminapi.Response{}, adminapi.ErrUnavailable
		}
		return adminapi.Response{OK: true}, nil
	}
	spawn := func() error { spawned++; return nil }
	if err := startContainerSupervisor(t.Context(), func() bool { return false }, spawn, "/log"); err != nil || spawned != 1 || polls != 3 {
		t.Fatalf("err=%v spawned=%d polls=%d", err, spawned, polls)
	}
	// One already runs: it is not started twice.
	spawned, polls = 0, 0
	if err := startContainerSupervisor(t.Context(), func() bool { return true }, spawn, "/log"); err != nil || spawned != 0 {
		t.Fatalf("running: err=%v spawned=%d", err, spawned)
	}
	// A service that never answers is a bounded failure naming the log.
	containerSupervisorWait = 20 * time.Millisecond
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	if err := startContainerSupervisor(t.Context(), func() bool { return true }, spawn, "/log"); err == nil || !strings.Contains(err.Error(), "/log") {
		t.Fatalf("never answered: %v", err)
	}
	failure := errors.New("no pb")
	if err := startContainerSupervisor(t.Context(), func() bool { return false }, func() error { return failure }, "/log"); !errors.Is(err, failure) {
		t.Fatalf("spawn failure: %v", err)
	}
}
