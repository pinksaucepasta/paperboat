package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Helper: a worker stand-in that reads its control input to the end, then exits 7 (a kill would
// not give 7). The stop must be a graceful one: the worker's deferred shutdown sends the offline goodbye (G-09).
func TestWorkerStopHelper(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_WORKER_STOP_HELPER") != "1" {
		t.Skip("helper process")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(7)
}

func TestWorkerContextEndClosesControlInsteadOfKilling(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerStopHelper$")
	command.Env = append(os.Environ(), "PAPERBOAT_TEST_WORKER_STOP_HELPER=1")
	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	closeControl := configureWorkerStop(command, control, 30*time.Second)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	err = command.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("worker after its context ended: %v; want the graceful exit 7, not a kill", err)
	}
	if err := closeControl(); err != nil {
		t.Fatalf("a second close of the control input: %v", err)
	}
}

func TestWorkerStopKillsAfterGrace(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	// The helper ignores its stdin, so only the kill after the grace ends it.
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerStopHangHelper$")
	command.Env = append(os.Environ(), "PAPERBOAT_TEST_WORKER_HANG_HELPER=1")
	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	configureWorkerStop(command, control, 500*time.Millisecond)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	started := time.Now()
	_ = command.Wait()
	if elapsed := time.Since(started); elapsed > 20*time.Second {
		t.Fatalf("a worker ignoring its stop was not killed after the grace: %v", elapsed)
	}
}

func TestWorkerStopHangHelper(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_WORKER_HANG_HELPER") != "1" {
		t.Skip("helper process")
	}
	time.Sleep(time.Minute)
}

func TestServiceInputCloseStopsOnlyWhenTheServiceAskedForIt(t *testing.T) {
	reader, writer := io.Pipe()
	t.Setenv(ServiceStopInputEnv, "")
	ctx, cancel := stopOnServiceInputClose(t.Context(), reader)
	defer cancel()
	_ = writer.Close()
	select {
	case <-ctx.Done():
		t.Fatal("stopped without the service's stop input")
	case <-time.After(100 * time.Millisecond):
	}

	reader, writer = io.Pipe()
	t.Setenv(ServiceStopInputEnv, "1")
	ctx, cancel = stopOnServiceInputClose(t.Context(), reader)
	defer cancel()
	if os.Getenv(ServiceStopInputEnv) != "" {
		t.Fatal("the stop-input variable would reach this process's children")
	}
	select {
	case <-ctx.Done():
		t.Fatal("stopped before the stop input closed")
	case <-time.After(100 * time.Millisecond):
	}
	_ = writer.Close()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("closing the service's stop input did not stop the workload")
	}
}
