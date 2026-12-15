package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A panic in a probe goroutine killed the watchdog with a stderr trace only. Now it is one tracker event with the
// panic's stack, sent before the process still crashes (status 2).
func TestProbePanicIsReportedOnceAndStillCrashes(t *testing.T) {
	if os.Getenv("PAPERBOAT_WATCHDOG_PANIC_CHILD") == "1" {
		tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"exception"`) {
				fmt.Fprintln(os.Stderr, "tracker received the panic event")
			}
		}))
		configPath := filepath.Join(os.Getenv("PAPERBOAT_WATCHDOG_PANIC_DIR"), "watchdog.json")
		config, _ := json.Marshal(configuration{Targets: []target{{Monitor: "pb-watchdog-panic-test", URL: "http://127.0.0.1:1/readyz"}}})
		if os.WriteFile(configPath, config, 0o600) != nil {
			os.Exit(3)
		}
		os.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
		os.Setenv("PAPERBOAT_SENTRY_DSN", strings.Replace(tracker.URL, "http://", "http://public@", 1)+"/1")
		os.Setenv("PAPERBOAT_SENTRY_RELEASE", "watchdog-test")
		os.Setenv("PAPERBOAT_SENTRY_ENVIRONMENT", "test")
		probe = func(context.Context, string, time.Duration) error { panic("boom-in-probe") }
		_ = run(context.Background(), []string{configPath}, io.Discard)
		time.Sleep(time.Minute) // main's safego.Hold: the panic ends the process first
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProbePanicIsReportedOnceAndStillCrashes$")
	command.Env = append(os.Environ(), "PAPERBOAT_WATCHDOG_PANIC_CHILD=1", "PAPERBOAT_WATCHDOG_PANIC_DIR="+t.TempDir(), "GOTRACEBACK=single")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(output.String(), "boom-in-probe") {
		t.Fatalf("exit = %v, want the status 2 of the unrecovered panic\n%s", err, output.String())
	}
	if got := strings.Count(output.String(), "tracker received the panic event"); got != 1 {
		t.Fatalf("panic events = %d, want 1\n%s", got, output.String())
	}
}
