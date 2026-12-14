//go:build windows

package hostruntimecmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsWorkerOwnedOutputCancellationAndConcurrentReap(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerOutputHelper$")
	command.Env = append(os.Environ(), "PAPERBOAT_WORKER_OUTPUT_HELPER=1")
	command.WaitDelay = time.Second
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = control.Close(); _ = command.Process.Kill() }()
	worker := &windowsRuntimeWorker{command: command, stdout: stdout, lines: bufio.NewReader(stdout), workerID: "owned-output"}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = worker.Stop(stopCtx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := worker.Ready(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("owned read cancellation: %T %v", err, causeTexts(err))
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	results := make(chan error, 2)
	for n := 0; n < 2; n++ {
		group.Add(1)
		go func() {
			defer group.Done()
			// The helper takes over 1 s to start under -race; the bound only catches a hung reap.
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			results <- worker.Stop(stopCtx)
		}()
	}
	group.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatalf("concurrent cleanup: %T %v", err, causeTexts(err))
		}
	}
	if worker.command.ProcessState == nil || !worker.command.ProcessState.Exited() {
		t.Fatal("worker was not reaped")
	}
}

func TestWindowsWorkerOutputHelper(t *testing.T) {
	if os.Getenv("PAPERBOAT_WORKER_OUTPUT_HELPER") != "1" {
		return
	}
	_, _ = io.WriteString(os.Stdout, "ready ")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestWindowsWorkerThatExitsDuringActivationReportsItsOwnCause(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerExitHelper$")
	command.Env = append(os.Environ(), "PAPERBOAT_WORKER_EXIT_HELPER=1")
	command.WaitDelay = time.Second
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &tailBuffer{limit: 2048}
	command.Stderr = stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	worker := &windowsRuntimeWorker{command: command, control: control, stdout: stdout, stderr: stderr, lines: bufio.NewReader(stdout), workerID: "exits"}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = worker.Stop(stopCtx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := worker.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = worker.Activate(ctx)
	if !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "pb: the session owner is unavailable") {
		t.Fatalf("activation failure lost the worker's cause: %v", err)
	}
}

func TestWindowsWorkerExitHelper(t *testing.T) {
	if os.Getenv("PAPERBOAT_WORKER_EXIT_HELPER") != "1" {
		return
	}
	_, _ = io.WriteString(os.Stdout, "ready 1 1\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	_, _ = io.WriteString(os.Stderr, "pb: the session owner is unavailable\n")
	os.Exit(1)
}

// causeTexts lists the messages under a failure whose own message is fixed (a CommandFailure hides its causes).
func causeTexts(err error) []string {
	var texts []string
	var walk func(error)
	walk = func(err error) {
		switch inner := err.(type) {
		case interface{ Unwrap() []error }:
			for _, cause := range inner.Unwrap() {
				walk(cause)
			}
		case interface{ Unwrap() error }:
			texts = append(texts, err.Error())
			walk(inner.Unwrap())
		default:
			texts = append(texts, err.Error())
		}
	}
	walk(err)
	return texts
}

// The host child ending cancels the context the worker was started with; the worker must outlive it until hostd
// stops it, or it never sends the offline goodbye of `pb service stop` (G-09).
func TestWindowsWorkerSurvivesTheCancellationOfItsStartContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	command := windowsWorkerCommand(ctx, os.Args[0], "-test.run=^TestWindowsWorkerOutputHelper$")
	if command.SysProcAttr == nil || !command.SysProcAttr.HideWindow || command.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatal("the worker command does not hide its console window")
	}
	command.Env = append(os.Environ(), "PAPERBOAT_WORKER_OUTPUT_HELPER=1")
	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	defer func() { _ = control.Close(); _ = command.Process.Kill() }()
	cancel()
	select {
	case err := <-exited:
		t.Fatalf("canceling the start context ended the worker: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	_ = control.Close() // hostd's stop: the worker's control pipe closes and it exits by itself
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not exit when its control pipe closed")
	}
}
