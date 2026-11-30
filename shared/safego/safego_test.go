package safego

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

const scenarioEnv = "PAPERBOAT_SAFEGO_SCENARIO"

// explodeInGoroutine names the panic site the crash output and the captured stack must show.
func explodeInGoroutine() { panic("boom-in-worker") }

// runScenario is the child process: it crashes (or not) and never returns to the test framework.
func runScenario(scenario string) {
	if scenario != "no_reporter" {
		SetReporter(func() {
			stack := make([]byte, 8<<10)
			stack = stack[:runtime.Stack(stack, false)]
			fmt.Fprintf(os.Stdout, "CAPTURE panic_site=%v\n", strings.Contains(string(stack), "explodeInGoroutine"))
			if scenario == "capture_panics" {
				panic("reporter broke")
			}
			if scenario == "capture_hangs" {
				select {}
			}
		}, func(ctx context.Context) {
			if scenario == "flush_hangs" {
				select {}
			}
			if scenario == "main_finishes" {
				time.Sleep(300 * time.Millisecond) // main is already past the goroutine's signal
			}
			fmt.Fprintln(os.Stdout, "FLUSH")
		})
	}
	done := make(chan struct{})
	go func() {
		defer Report()
		defer close(done) // a goroutine's own defers run before its panic is reported
		if scenario != "clean" {
			explodeInGoroutine()
		}
	}()
	<-done
	switch scenario {
	case "clean":
	case "main_finishes":
		for !crashing.Load() {
			time.Sleep(time.Millisecond)
		}
		Hold()
	default:
		time.Sleep(time.Minute) // the panic ends the process first
	}
	Hold()
	os.Exit(0)
}

func TestPanicIsReportedOnceAndStillCrashes(t *testing.T) {
	if scenario := os.Getenv(scenarioEnv); scenario != "" {
		runScenario(scenario)
	}
	for _, c := range []struct {
		scenario        string
		captures, flush int
	}{
		{scenario: "report", captures: 1, flush: 1},
		{scenario: "main_finishes", captures: 1, flush: 1},
		{scenario: "capture_panics", captures: 1, flush: 1},
		{scenario: "flush_hangs", captures: 1},
		{scenario: "capture_hangs", captures: 1},
		{scenario: "no_reporter"},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			stdout, stderr, code, elapsed := runChild(t, c.scenario)
			if code != 2 {
				t.Fatalf("exit status = %d, want the 2 of an unrecovered panic\n%s", code, stderr)
			}
			if !strings.Contains(stderr, "panic: boom-in-worker") || !strings.Contains(stderr, "explodeInGoroutine") && c.scenario != "capture_hangs" {
				t.Fatalf("crash output lost the panic or its site:\n%s", stderr)
			}
			if got := strings.Count(stdout, "CAPTURE panic_site=true"); got != c.captures || strings.Count(stdout, "CAPTURE") != c.captures {
				t.Fatalf("reports = %d, want %d (stdout %q)", got, c.captures, stdout)
			}
			if got := strings.Count(stdout, "FLUSH"); got != c.flush {
				t.Fatalf("flushes = %d, want %d", got, c.flush)
			}
			if elapsed > 30*time.Second {
				t.Fatalf("a hung reporter delayed the crash by %s", elapsed)
			}
		})
	}
	t.Run("clean", func(t *testing.T) {
		stdout, stderr, code, _ := runChild(t, "clean")
		if code != 0 || strings.Contains(stdout, "CAPTURE") || strings.Contains(stderr, "panic") {
			t.Fatalf("clean goroutine: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func runChild(t *testing.T, scenario string) (string, string, int, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPanicIsReportedOnceAndStillCrashes$")
	command.Env = append(os.Environ(), scenarioEnv+"="+scenario, "GOTRACEBACK=single")
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	started := time.Now()
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), stderr.String(), 0, time.Since(started)
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode(), time.Since(started)
	}
	t.Fatal(err)
	return "", "", 0, 0
}
