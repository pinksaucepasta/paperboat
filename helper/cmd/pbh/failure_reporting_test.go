package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A self-host runtime child that keeps exiting is one tracker event per streak, not one per restart; a child that
// stayed up ends the streak with one recovery record, and another failure still gets through.
func TestSelfhostChildCrashLoopIsOneEventPerStreak(t *testing.T) {
	var recoveries int
	reporter, events, err := reporting.NewRecordingReporter("paperboat-selfhost", func(f reporting.Fault) {
		if f.StreakFailures > 0 {
			recoveries++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	exited := errors.New("container exited with status 1")
	for streak := 1; streak <= 2; streak++ {
		for i := 0; i < 1000; i++ {
			observeSelfhost(ctx, reporter, "selfhost_child", exited)
		}
		if got := len(events()); got != streak {
			t.Fatalf("streak %d of 1000 exits: %d events", streak, got)
		}
		observeSelfhost(ctx, reporter, "selfhost_child", nil)
		if recoveries != streak {
			t.Fatalf("streak %d: %d recoveries", streak, recoveries)
		}
	}
	reporter.CaptureFailure(ctx, "selfhost_command", errors.New("install failed"))
	if got := len(events()); got != 3 {
		t.Fatalf("an unrelated failure: %d events, want 3", got)
	}
}

// A panic in a supervisor goroutine is reported once and still ends pbh as an unrecovered panic does.
func TestGoroutinePanicIsReportedOnceAndStillCrashes(t *testing.T) {
	if os.Getenv("PAPERBOAT_GOROUTINE_PANIC_CHILD") == "1" {
		reporter, err := reporting.NewOrDisabled("paperboat-selfhost")
		if err != nil {
			os.Exit(3)
		}
		reportGoroutinePanics(context.Background(), reporter)
		go func() {
			defer safego.Report()
			panic("boom-in-supervisor")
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
	if got := strings.Count(output.String(), "pbh stopped after an internal process panic; support reference support_"); got != 1 {
		t.Fatalf("reports = %d, want 1\n%s", got, output.String())
	}
}
