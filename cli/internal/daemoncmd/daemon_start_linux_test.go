//go:build linux

package daemoncmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
