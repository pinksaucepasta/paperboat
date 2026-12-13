package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// mainExit's own wiring: a panic on the main goroutine is recovered there, reported once with a support
// reference, its panic detail lands on stderr, and the exit code is 1 — as text, or as one JSON
// envelope on stdout under --json. No command panics on demand, so the child branch (the
// goroutine-panic test's idiom) swaps runCLI for a panicking stub and runs the real mainExit.
// "uninstall" keeps diagnostics in memory, so the child writes nothing to the host state root.
func TestCovR2MainMainExitPanicReportsAndExits1(t *testing.T) {
	if mode := os.Getenv("PAPERBOAT_COVR2MAIN_MAINEXIT_CHILD"); mode != "" {
		if mode == "json" {
			os.Args = []string{"pb", "uninstall", "--json"}
		} else {
			os.Args = []string{"pb", "uninstall"}
		}
		runCLI = func(context.Context, []string, io.Writer, io.Writer, *errorreport.Reporter) int {
			panic("covr2main process panic")
		}
		os.Exit(mainExit())
	}
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			// A short root: the child resolves the local API socket below it, and macOS t.TempDir()
			// paths are too long for a unix socket (localapi.ErrInvalidConfig in the child's TestMain).
			shortBase := "/tmp"
			if runtime.GOOS == "windows" {
				shortBase = "" // no /tmp; the Windows local API is a named pipe, so any temp dir works
			}
			stateRoot, err := os.MkdirTemp(shortBase, "pbcovr2-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(stateRoot) })
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCovR2MainMainExitPanicReportsAndExits1$")
			command.Env = append(os.Environ(),
				"PAPERBOAT_COVR2MAIN_MAINEXIT_CHILD="+mode,
				"PB_TELEMETRY=off",
				"PB_SENTRY_DSN=",
				"PAPERBOAT_RUNTIME_STATE_ROOT="+stateRoot,
				"GOTRACEBACK=single")
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err = command.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("child exit = %v, want 1: stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), "pb: panic: covr2main process panic") {
				t.Fatalf("panic detail missing from stderr: %q", stderr.String())
			}
			if mode == "json" {
				var envelope struct {
					SchemaVersion string `json:"schema_version"`
					OK            bool   `json:"ok"`
					Error         *struct {
						Code             string `json:"code"`
						SupportReference string `json:"support_reference"`
					} `json:"error"`
				}
				if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
					t.Fatalf("stdout is not one JSON envelope: %v: %q", err, stdout.String())
				}
				// The constructed unexpected_failure code is projected to the public api_error code.
				if envelope.SchemaVersion != "1.0" || envelope.OK || envelope.Error == nil || envelope.Error.Code != "api_error" {
					t.Fatalf("envelope=%+v, want one api_error failure envelope", envelope)
				}
				if !supportref.Valid(envelope.Error.SupportReference) {
					t.Fatalf("support reference %q is not valid", envelope.Error.SupportReference)
				}
				if strings.Contains(stdout.String(), "stopped unexpectedly") {
					t.Fatalf("the text report leaked into JSON stdout: %q", stdout.String())
				}
				return
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout=%q, want empty: the text report belongs on stderr", stdout.String())
			}
			if got := strings.Count(stderr.String(), "pb: Paperboat stopped unexpectedly."); got != 1 {
				t.Fatalf("stopped-unexpectedly reports = %d, want 1: %q", got, stderr.String())
			}
			marker := "contact support with reference "
			index := strings.Index(stderr.String(), marker)
			if index < 0 {
				t.Fatalf("no support reference in stderr: %q", stderr.String())
			}
			reference := strings.TrimSuffix(strings.SplitN(stderr.String()[index+len(marker):], "\n", 2)[0], ".")
			if !supportref.Valid(reference) {
				t.Fatalf("support reference %q is not valid: %q", reference, stderr.String())
			}
		})
	}
}
