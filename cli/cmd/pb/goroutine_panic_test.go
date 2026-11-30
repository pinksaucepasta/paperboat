package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A panic in a long-lived goroutine is reported once by this process's reporter and still ends the process as an
// unrecovered panic does.
func TestGoroutinePanicIsReportedOnceAndStillCrashes(t *testing.T) {
	if os.Getenv("PAPERBOAT_GOROUTINE_PANIC_CHILD") == "1" {
		reportGoroutinePanics(context.Background(), errorreport.FromEnvironment(), "pb", func() { fmt.Fprintln(os.Stdout, "DIAGNOSTICS CLOSED") })
		go func() {
			defer safego.Report()
			panic("boom-in-worker")
		}()
		time.Sleep(time.Minute) // the panic ends the process first
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGoroutinePanicIsReportedOnceAndStillCrashes$")
	command.Env = append(os.Environ(), "PAPERBOAT_GOROUTINE_PANIC_CHILD=1", "GOTRACEBACK=single")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("exit = %v, want the status 2 of an unrecovered panic\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "panic: boom-in-worker") {
		t.Fatalf("the crash lost its panic:\n%s", output.String())
	}
	if got := strings.Count(output.String(), "pb: Paperboat stopped unexpectedly."); got != 1 {
		t.Fatalf("reports = %d, want 1\n%s", got, output.String())
	}
	if got := strings.Count(output.String(), "DIAGNOSTICS CLOSED"); got != 1 {
		t.Fatalf("reports = %d, want 1\n%s", got, output.String())
	}
}
