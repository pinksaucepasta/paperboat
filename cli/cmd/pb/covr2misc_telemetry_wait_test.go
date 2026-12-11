package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localwait"
)

// writeDoctorTelemetry always prints the telemetry line; the best-effort support line follows only
// when telemetry is off for a reason other than the build having no reporting address.
func TestCovR2MiscWriteDoctorTelemetry(t *testing.T) {
	const bestEffort = "  Support is best-effort: no crash reports or failure counts reach Paperboat. Attach the output of pb bugreport to support requests.\n"
	for _, tc := range []struct {
		name        string
		telemetry   string // PB_TELEMETRY value
		unavailable bool
		want        string
	}{
		{"off by env prints the best-effort line", "0", false, "Telemetry: off (set by PB_TELEMETRY or PB_SENTRY_ENABLED)\n" + bestEffort},
		{"on by env prints no best-effort line", "1", false, "Telemetry: on (set by PB_TELEMETRY or PB_SENTRY_ENABLED)\n"},
		{"unavailable build prints no best-effort line", "", true, "Telemetry: off (not included in this build)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PB_TELEMETRY", tc.telemetry)
			t.Setenv("PB_SENTRY_ENABLED", "")
			t.Setenv("PB_SENTRY_DSN", "")
			if tc.unavailable {
				t.Setenv("PAPERBOAT_CONFIG", filepath.Join(t.TempDir(), "config.json"))
				original := buildinfo.DefaultSentryDSN
				t.Cleanup(func() { buildinfo.DefaultSentryDSN = original })
				buildinfo.DefaultSentryDSN = ""
			}
			var output bytes.Buffer
			writeDoctorTelemetry(&output)
			if output.String() != tc.want {
				t.Fatalf("output = %q, want %q", output.String(), tc.want)
			}
		})
	}
}

// The non-JSON wait result goes to stdout only when ready and to stderr for every failure outcome;
// an unknown outcome prints nothing anywhere.
func TestCovR2MiscWriteWaitResult(t *testing.T) {
	base := localwait.Result{
		Condition:          "covr2misc-transport",
		Code:               "covr2misc-code",
		SnapshotGeneration: 42,
		Machine:            localapi.MachineStatus{Alias: "covr2misc-machine", RuntimeState: "covr2misc-running"},
	}
	for _, tc := range []struct {
		name       string
		outcome    string
		wantStdout string
		wantStderr string
	}{
		{"ready", "ready", "covr2misc-machine is ready for covr2misc-transport (covr2misc-running, generation 42).\n", ""},
		{"timeout", "timeout", "", "pb: Timed out waiting for covr2misc-machine to become ready for covr2misc-transport.\n"},
		{"canceled", "canceled", "", "pb: Operation canceled.\n"},
		{"failed", "failed", "", "pb: covr2misc-machine cannot become ready for covr2misc-transport (covr2misc-code).\n"},
		{"unknown outcome is silent", "covr2misc-unknown", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := base
			result.Outcome = tc.outcome
			var stdout, stderr bytes.Buffer
			writeWaitResult(&stdout, &stderr, result)
			if stdout.String() != tc.wantStdout || stderr.String() != tc.wantStderr {
				t.Fatalf("stdout = %q, stderr = %q, want stdout %q, stderr %q", stdout.String(), stderr.String(), tc.wantStdout, tc.wantStderr)
			}
		})
	}
}

// An elevated re-run already reported itself where it failed: main takes its code from ExitCode()
// and the failure must not be reported again, while a fault joined beside it still is.
func TestCovR2MiscRerunExitIsNotReportedAgain(t *testing.T) {
	err := adminclient.RerunExit{Code: 7}
	failure := classifyCommandFailure(err)
	if failure.kind != commandNativeExit {
		t.Fatalf("kind = %v, want commandNativeExit", failure.kind)
	}
	exit, ok := failure.owner.(interface{ ExitCode() int })
	if !ok || exit.ExitCode() != 7 {
		t.Fatalf("owner %T does not carry exit code 7", failure.owner)
	}
	if unexpectedCLIError(err) {
		t.Fatal("an elevated re-run exit is reported again")
	}
	if !unexpectedCLIError(errors.Join(err, errors.New("covr2misc bug"))) {
		t.Fatal("a fault beside the re-run exit is no longer reported")
	}
}
