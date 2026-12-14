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

// win-diff-1 W5 + W6: the UAC re-run releases its pin on pb.exe once the child is launched (the child may rename
// its own image aside: uninstall from the installed path), and a cancelled caller ends the child instead of leaving
// it running unattended.
func TestRerunElevatedReleasesThePinAndEndsTheChildOnCancel(t *testing.T) {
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
		return windows.OpenProcess(rerunChildAccess, false, uint32(command.Process.Pid))
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := RerunElevated(ctx, executable, nil); result <- err }()
	command := <-started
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
	case <-time.After(10 * time.Second):
		t.Fatal("a cancelled re-run kept waiting")
	}
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		_ = command.Process.Kill()
		t.Fatal("the elevated child outlived its cancelled caller")
	}
}

// W5: the re-run's job kills the child when its last handle closes (the caller died).
func TestRerunJobKillsTheChildWhenClosed(t *testing.T) {
	command := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), "-n", "60", "127.0.0.1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill() }()
	process, err := windows.OpenProcess(rerunChildAccess, false, uint32(command.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	job, err := rerunJob(process)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.CloseHandle(job); err != nil {
		t.Fatal(err)
	}
	if event, err := windows.WaitForSingleObject(process, 10_000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("the child survived its job: %#x, %v", event, err)
	}
}

// rerunChildAccess is what RerunElevated does with the child's handle: wait, read its exit code, end it, tie it to a job.
const rerunChildAccess = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_TERMINATE | windows.PROCESS_SET_QUOTA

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
