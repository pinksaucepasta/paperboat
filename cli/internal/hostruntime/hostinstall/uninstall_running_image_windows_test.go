//go:build windows

package hostinstall

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Restored from main 15fc66e584 (purge_running_image_windows_test.go, remove_running_image_windows_test.go) onto the
// one-service Uninstall: terminateInstalledProcesses ends what runs from the installed pb.exe, removeOwnedTree removes
// the tree and leaves a file still in use to the next restart.

// TestHelperStaysRunningUntilStdinCloses is the program the tests below start from a copy of this test binary: a
// running pb.exe whose image Windows will not delete.
func TestHelperStaysRunningUntilStdinCloses(t *testing.T) {
	if os.Getenv("PB_TEST_STAY_RUNNING") != "1" {
		t.Skip("runs only as the running image of the uninstall tests")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// startRunningImage runs a copy of this test binary as image until stop (or the test's end).
func startRunningImage(t *testing.T, image string) (exited <-chan struct{}, stop func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(image), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, body, 0o700); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(image, "-test.run=^TestHelperStaysRunningUntilStdinCloses$")
	running.Env = append(os.Environ(), "PB_TEST_STAY_RUNNING=1")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = running.Wait(); close(done) }()
	stop = func() {
		_ = stdin.Close()
		<-done
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = running.Process.Kill()
		<-done
	})
	if err := os.Remove(image); err == nil {
		t.Fatal("fixture: Windows deleted the image of a running program")
	}
	return done, stop
}

func waitImageExited(t *testing.T, exited <-chan struct{}) {
	t.Helper()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the process running from the install is still running")
	}
}

// recordRestartDeletions replaces the boot-time deletion with a record of what would be deleted.
func recordRestartDeletions(t *testing.T) *[]string {
	t.Helper()
	var registered []string
	restore := deleteWindowsFileAtRestart
	deleteWindowsFileAtRestart = func(path *uint16) error {
		registered = append(registered, windows.UTF16PtrToString(path))
		return nil
	}
	t.Cleanup(func() { deleteWindowsFileAtRestart = restore })
	return &registered
}

// longPathTempDir is t.TempDir without 8.3 short names: process image names are compared as full long paths.
func longPathTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func requireElevatedForOwnedTree(t *testing.T) {
	t.Helper()
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required: removeOwnedTree removes only an Administrators-owned tree")
	}
}

// Windows Sandbox, 2026-11-10: an old `pb login` kept running from the install; the uninstall removed the install
// root before ending it, got "Access is denied" and reported failure with most of the product left. Ended first, the
// root goes at once and nothing is left to the restart.
func TestUninstallEndsARunningImageBeforeRemovingItsRoot(t *testing.T) {
	requireElevatedForOwnedTree(t)
	root := filepath.Join(longPathTempDir(t), "Paperboat")
	makeAdministratorsOwnedTreeRoot(t, root)
	image := filepath.Join(root, "bin", "pb.exe")
	exited, _ := startRunningImage(t, image)
	registered := recordRestartDeletions(t)

	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatalf("end the processes that run from the install: %v", err)
	}
	waitImageExited(t, exited)
	if atRestart, err := removeOwnedTreeAtRestart(root); err != nil || atRestart {
		t.Fatalf("remove the install after its processes ended: atRestart=%v err=%v, want false and nil", atRestart, err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the install root is still there: %v", err)
	}
	if len(*registered) != 0 {
		t.Fatalf("left to the restart although nothing was in use: %v", *registered)
	}
}

// A running image nobody can free before its holder exits is moved aside, so its name is free for a reinstall before
// the restart, and registered for deletion at the restart: the file first, then the directories from the inside out
// (Windows deletes a directory only when empty). What is not in use goes now; a later run removes the rest.
func TestInstalledImageStillInUseIsDeletedAtRestart(t *testing.T) {
	requireElevatedForOwnedTree(t)
	root := filepath.Join(longPathTempDir(t), "Paperboat")
	makeAdministratorsOwnedTreeRoot(t, root)
	image := filepath.Join(root, "bin", "pb.exe")
	_, stop := startRunningImage(t, image)
	for _, path := range []string{filepath.Join(root, "bin", "note.txt"), filepath.Join(root, "state", "x.json")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	registered := recordRestartDeletions(t)

	// Reported, so Uninstall returns ErrRemovalAtRestart and pb uninstall tells the user a restart finishes it.
	if atRestart, err := removeOwnedTreeAtRestart(root); err != nil || !atRestart {
		t.Fatalf("a tree with a running image: atRestart=%v err=%v; want what is in use left to the restart", atRestart, err)
	}
	if _, err := os.Lstat(image); !os.IsNotExist(err) {
		t.Fatalf("the running image kept its name: a reinstall's pb.exe would be deleted at the restart: %v", err)
	}
	// Windows renames a folder holding a running image aside too, so the aside image may sit under bin\ or
	// under the renamed-aside directories; the restart registrations must name the aside locations that are
	// actually on disk, the file first, then the directories from the inside out.
	var retired []string
	if err := filepath.WalkDir(filepath.Dir(root), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasPrefix(entry.Name(), "pb.exe.delete-") {
			retired = append(retired, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 {
		t.Fatalf("images moved aside = %v, want one", retired)
	}
	want := []string{retired[0], filepath.Dir(retired[0]), filepath.Dir(filepath.Dir(retired[0]))}
	if fmt.Sprint(*registered) != fmt.Sprint(want) {
		t.Fatalf("registered for deletion at restart:\n got %v\nwant %v", *registered, want)
	}
	for _, path := range []string{filepath.Join(root, "bin", "note.txt"), filepath.Join(root, "state")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was not in use and stayed: %v", path, err)
		}
	}

	stop()
	if err := removeOwnedTree(root); err != nil {
		t.Fatalf("after the process ended: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the install root is still there: %v", err)
	}
	if len(*registered) != len(want) {
		t.Fatalf("a free tree was left to the restart: %v", (*registered)[len(want):])
	}
}

// Security review, 2026-11-10: a process ID read from a snapshot can be reused by another program before it is
// opened. Only a process whose image, read through the handle that ends it, is the installed pb.exe is ended: one
// with the same file name elsewhere is not.
func TestInstalledProcessWithAnotherImageIsNotEnded(t *testing.T) {
	base := longPathTempDir(t)
	image := filepath.Join(base, "running", "pb.exe")
	exited, _ := startRunningImage(t, image)

	if err := terminateInstalledProcesses(filepath.Join(base, "listed", "pb.exe")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("a pb.exe that is not the installed one was ended")
	case <-time.After(500 * time.Millisecond):
	}
	if err := terminateInstalledProcesses(image); err != nil {
		t.Fatal(err)
	}
	waitImageExited(t, exited)
}
