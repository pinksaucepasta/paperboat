//go:build windows

package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func swapFixture(t *testing.T, installed bool) (dir, binary, staged string) {
	t.Helper()
	dir = t.TempDir()
	binary = filepath.Join(dir, "pb.exe")
	staged = filepath.Join(dir, ".pb.new-1.exe")
	writeFile(t, staged, "new")
	if installed {
		writeFile(t, binary, "old")
	}
	return dir, binary, staged
}

func requireFileBody(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s = %q (%v), want %q", filepath.Base(path), got, err, want)
	}
}

func requireNoAsideImage(t *testing.T, dir string) {
	t.Helper()
	if matches, _ := filepath.Glob(filepath.Join(dir, "pb.old-*.exe")); len(matches) != 0 {
		t.Fatalf("a moved-aside image was left: %v", matches)
	}
}

// Restored from main 15fc66e584 TestWindowsRuntimeSlotRotationKeepsTheRollbackImage: a failed rename must leave the
// slot as it was. Here the slot is pb.exe: when the staged file cannot be moved in, the running pb.exe that was
// moved aside goes back, so the machine never ends with no pb.exe (replace_windows.go swapIn restore branch).
func TestWindowsSwapPutsTheRunningBinaryBackWhenTheNewOneCannotMoveIn(t *testing.T) {
	dir, binary, staged := swapFixture(t, true)
	// os.Open shares read and write but not delete, so the rename of this file fails as it does for a held image.
	held, err := os.Open(staged)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := swapIn(context.Background(), staged, binary, "2026.12.9.1"); err == nil {
		t.Fatal("a staged file that could not be moved in was reported as installed")
	}
	requireFileBody(t, binary, "old")
	requireFileBody(t, staged, "new")
	requireNoAsideImage(t, dir)
}

// A pb.exe that cannot be moved aside (another process holds it without delete sharing) fails the swap before
// anything else moves: pb.exe and the staged file stay exactly as they were.
func TestWindowsSwapChangesNothingWhenTheRunningBinaryCannotMoveAside(t *testing.T) {
	dir, binary, staged := swapFixture(t, true)
	held, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	err = swapIn(context.Background(), staged, binary, "2026.12.9.1")
	if err == nil {
		t.Fatal("a pb.exe that could not be moved aside was replaced")
	}
	// The error must be the aside move's own failure. Proceeding past it (the early return removed) reaches the
	// restore move of an aside that was never created, whose os.ErrNotExist joined into the result gives the
	// same end state this test asserts below: end state alone cannot tell the two apart.
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("swapIn = %v; want the aside move's failure, not a proceeded-to-restore ErrNotExist", err)
	}
	requireFileBody(t, binary, "old")
	requireFileBody(t, staged, "new")
	requireNoAsideImage(t, dir)
}

// Restored from main 15fc66e584 TestWindowsRuntimeSlotRotationWithoutCurrentKeepsTheRollback: with no installed
// pb.exe to move aside (swapIn ignores os.ErrNotExist for that move), the staged one is still installed, and the
// rollback copy in the update directory is not part of the swap at all.
func TestWindowsSwapWithoutAnInstalledBinaryInstallsTheStagedOne(t *testing.T) {
	dir, binary, staged := swapFixture(t, false)
	if err := swapIn(context.Background(), staged, binary, "2026.12.9.1"); err != nil {
		t.Fatal(err)
	}
	requireFileBody(t, binary, "new")
	if _, err := os.Lstat(staged); !os.IsNotExist(err) {
		t.Fatalf("the staged file was left after it was moved in: %v", err)
	}
	requireNoAsideImage(t, dir)
}
