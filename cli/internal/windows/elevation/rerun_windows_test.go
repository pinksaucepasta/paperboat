//go:build windows

package elevation

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// win-diff-1 W6: the UAC re-run releases its pin on pb.exe once the child is launched, so the child may rename its
// own image aside (uninstall from the installed path). W5: a cancelled caller returns at once; it cannot end the
// high-integrity child itself, which stops when this process exits (TestWatchParentCancelsWhenTheParentEnds).
func TestRerunElevatedReleasesThePinAndReturnsOnCancel(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "pb.exe")
	copyFile(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), executable)
	started := make(chan *exec.Cmd, 1)
	previous := rerunLaunch
	t.Cleanup(func() { rerunLaunch = previous })
	rerunLaunch = func(path, _, _ string) (windows.Handle, error) {
		command := exec.Command(path, "-n", "60", "127.0.0.1")
		if err := command.Start(); err != nil {
			return 0, err
		}
		started <- command
		return windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(command.Process.Pid))
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := RerunElevated(ctx, executable, nil); result <- err }()
	command := <-started
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	var renameErr error
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if renameErr = os.Rename(executable, executable+".old"); renameErr == nil {
			break
		}
	}
	if renameErr != nil {
		t.Errorf("the running child's image could not be renamed aside: %v", renameErr)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("a cancelled re-run kept waiting")
	}
}

// W5 (review): Ctrl-C while the UAC prompt is still open returned only once the prompt was answered.
func TestRerunElevatedReturnsOnCancelWhileThePromptIsOpen(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "pb.exe")
	copyFile(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), executable)
	answered := make(chan struct{})
	previous := rerunLaunch
	t.Cleanup(func() { close(answered); rerunLaunch = previous })
	rerunLaunch = func(string, string, string) (windows.Handle, error) {
		<-answered // the prompt stays open
		return 0, windows.ERROR_CANCELLED
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := RerunElevated(ctx, executable, nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

// W5 (review): the elevated child stops when the pb that re-ran it ends. Same-integrity seam: the parent here is a
// process this test starts and kills; across integrity levels the child opens its medium-integrity parent the same
// way (SYNCHRONIZE is granted downwards).
func TestWatchParentCancelsWhenTheParentEnds(t *testing.T) {
	command := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), "-n", "60", "127.0.0.1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(command.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	cancelled := make(chan struct{})
	go watchParent(parent, func() { close(cancelled) })
	select {
	case <-cancelled:
		t.Fatal("cancelled while the parent runs")
	case <-time.After(200 * time.Millisecond):
	}
	_ = command.Process.Kill()
	_ = command.Wait()
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the child kept running after its parent ended")
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
}
