//go:build windows

package rootupdate

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// Restored from main 15fc66e584 (remove_running_image_windows_test.go, retired_images_windows_test.go,
// staged_runtime_windows_test.go) onto the one-slot updater: swapIn moves the running pb.exe aside per version and
// cleanupReplaced removes the aside images and staged downloads nothing holds any more.

// TestHelperStaysRunningUntilStdinCloses is the program TestWindowsInstallFreesTheNameOfARunningImage starts from a
// copy of this test binary: a running pb.exe whose image Windows will not delete.
func TestHelperStaysRunningUntilStdinCloses(t *testing.T) {
	if os.Getenv("PB_TEST_STAY_RUNNING") != "1" {
		t.Skip("runs only as the running image of TestWindowsInstallFreesTheNameOfARunningImage")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// Windows test machine, pb update --from: replacing pb.exe had to free the name of an image still running (the
// user's own pb, or the sessions child of an earlier version). It is moved aside, not deleted; the aside image stays
// while it runs and the next cleanup after it exits removes it.
func TestWindowsInstallFreesTheNameOfARunningImage(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	if err := os.WriteFile(binary, body, 0o755); err != nil {
		t.Fatal(err)
	}
	running := exec.Command(binary, "-test.run=^TestHelperStaysRunningUntilStdinCloses$")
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
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = running.Process.Kill()
		<-done
	})
	if err := os.Remove(binary); err == nil {
		t.Fatal("fixture: Windows deleted the image of a running program")
	}

	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatalf("replace a running pb.exe: %v", err)
	}
	if got, _ := os.ReadFile(binary); string(got) != "new binary" {
		t.Fatalf("pb.exe = %d bytes, want the new binary", len(got))
	}
	aside := filepath.Join(dir, "pb.old-2026.12.9.1.exe")
	cleanupReplaced(binary)
	if _, err := os.Lstat(aside); err != nil {
		t.Fatalf("the running image moved aside is gone: %v", err)
	}

	_ = stdin.Close()
	<-done
	cleanupReplaced(binary)
	if _, err := os.Lstat(aside); !os.IsNotExist(err) {
		t.Fatalf("the aside image was left after its process exited: %v", err)
	}
}

// cleanupReplaced removes only the exact names the updater creates, keeps one still held for a later start, and
// never reaches through a junction.
func TestWindowsCleanupReplacedRemovesOnlyFreeUpdaterFiles(t *testing.T) {
	base := t.TempDir()
	dir, outside := filepath.Join(base, "bin"), filepath.Join(base, "outside")
	for _, d := range []string{dir, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(dir, "pb.exe")
	free, held := filepath.Join(dir, "pb.old-2026.12.1.1.exe"), filepath.Join(dir, "pb.old-2026.12.2.1.exe")
	staged := filepath.Join(dir, ".pb.new-123.exe")
	kept := []string{binary, filepath.Join(dir, "pb.old-1.txt"), filepath.Join(dir, "pb.older.exe"), filepath.Join(outside, "pb.old-9.exe")}
	for _, path := range append([]string{free, held, staged}, kept...) {
		writeFile(t, path, "image")
	}
	link := filepath.Join(dir, "pb.old-link.exe")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v: %s", err, out)
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(held), windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0) // no sharing: cannot be deleted
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			windows.CloseHandle(handle)
		}
	})

	cleanupReplaced(binary)
	for _, path := range []string{free, staged, link} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was kept: %v", filepath.Base(path), err)
		}
	}
	if _, err := os.Lstat(held); err != nil {
		t.Fatalf("an aside image still in use is gone: %v", err)
	}
	for _, path := range kept {
		if got, err := os.ReadFile(path); err != nil || string(got) != "image" {
			t.Fatalf("%s changed: %q %v", path, got, err)
		}
	}

	windows.CloseHandle(handle)
	closed = true
	cleanupReplaced(binary)
	if _, err := os.Lstat(held); !os.IsNotExist(err) {
		t.Fatalf("the aside image was kept after it was released: %v", err)
	}
}

// A copy that fails its checks is never swapped in and leaves no staged download beside pb.exe.
func TestWindowsInstallFailureLeavesNoStagedFile(t *testing.T) {
	for name, check := range map[string]struct {
		length int64
		digest string
	}{
		"digest": {10, digestOf("other")},
		"length": {3, digestOf("new")},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			binary := filepath.Join(dir, "pb.exe")
			writeFile(t, binary, "old")
			source := filepath.Join(t.TempDir(), "new.exe")
			writeFile(t, source, "new binary")
			if err := installBinary(context.Background(), source, binary, check.length, check.digest, "2026.12.9.1"); err == nil {
				t.Fatal("installed a copy that failed its check")
			}
			if got, _ := os.ReadFile(binary); string(got) != "old" {
				t.Fatalf("pb.exe = %q", got)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Fatalf("left beside pb.exe: %v", entries)
			}
		})
	}
}
