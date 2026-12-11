//go:build windows

package hostruntimecmd

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func covR3win13BoundedExitReason(t *testing.T, worker *windowsRuntimeWorker) string {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- worker.ExitReason() }()
	select {
	case reason := <-done:
		return reason
	case <-time.After(10 * time.Second):
		t.Fatalf("ExitReason did not return within 10s")
	}
	return ""
}

func TestCovR3Win13WindowsWorkerExitReasonKeepsStatusAndTail(t *testing.T) {
	t.Run("exit 1 keeps status and stderr tail", func(t *testing.T) {
		command := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerExitHelper$")
		command.Env = append(os.Environ(), "PAPERBOAT_WORKER_EXIT_HELPER=1")
		command.WaitDelay = 5 * time.Second
		control, err := command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := &tailBuffer{limit: 2048}
		command.Stderr = stderr
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = control.Close()
			if command.Process != nil {
				_ = command.Process.Kill()
			}
		}()
		worker := &windowsRuntimeWorker{command: command, control: control, stderr: stderr}
		if _, err := io.WriteString(control, "activate-unbound\n"); err != nil {
			t.Fatal(err)
		}
		if err := control.Close(); err != nil {
			t.Fatal(err)
		}
		reason := covR3win13BoundedExitReason(t, worker)
		if !strings.Contains(reason, "exit status 1") {
			t.Fatalf("reason = %q, want the exit status kept", reason)
		}
		if !strings.Contains(reason, "; last output: ") || !strings.Contains(reason, "pb: the session owner is unavailable") {
			t.Fatalf("reason = %q, want the stderr tail kept", reason)
		}
	})
	t.Run("exit 0 with empty tail is exact", func(t *testing.T) {
		command := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerOutputHelper$")
		command.Env = append(os.Environ(), "PAPERBOAT_WORKER_OUTPUT_HELPER=1")
		command.WaitDelay = 5 * time.Second
		control, err := command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := &tailBuffer{limit: 2048}
		command.Stderr = stderr
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = control.Close()
			if command.Process != nil {
				_ = command.Process.Kill()
			}
		}()
		worker := &windowsRuntimeWorker{command: command, control: control, stderr: stderr}
		// Stdin EOF is this helper's cue to exit 0.
		if err := control.Close(); err != nil {
			t.Fatal(err)
		}
		reason := covR3win13BoundedExitReason(t, worker)
		if reason != "exit status 0" {
			t.Fatalf("reason = %q, want exactly exit status 0", reason)
		}
	})
}
