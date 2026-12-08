package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// GO-N: the whole command. pb daemon --foreground reports its own failed start, once and with the real cause; a
// refusal is only observed, and pb's final classifier adds nothing for the exit status.
func TestAForegroundStartFailureIsReportedOnce(t *testing.T) {
	for _, test := range []struct {
		name        string
		runtimeRoot string
		code        string
		errno       syscall.Errno
	}{
		{name: "state cannot be prepared", runtimeRoot: strings.Repeat("x", 300), code: "unexpected_cli_failure", errno: syscall.ENAMETOOLONG},
		{name: "not enrolled, no token", runtimeRoot: "runtime", code: "command_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", filepath.Join(home, test.runtimeRoot))
			t.Setenv("PAPERBOAT_CONTROL_URL", "https://control.example.invalid")
			for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "PAPERBOAT_WORKSPACE", "PAPERBOAT_ENROLLMENT_CREDENTIAL", "PAPERBOAT_MACHINE_ID", "PB_RECIPE", usermode.Env} {
				t.Setenv(key, "")
			}
			var faults []errorreport.Fault
			restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults = append(faults, fault) })
			defer restore()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"--no-customization", "daemon", "--foreground"}, &stdout, &stderr); code != 78 {
				t.Fatalf("exit code = %d, want 78 (%s)", code, stderr.String())
			}
			codes := []string{}
			for _, fault := range faults {
				codes = append(codes, fault.Code)
			}
			if !slices.Equal(codes, []string{test.code}) {
				t.Fatalf("reported %v, want [%s] (%s)", codes, test.code, stderr.String())
			}
			if test.errno != 0 && (faults[0].Errno != int(test.errno) || !strings.Contains(stderr.String(), faults[0].SupportReference)) {
				t.Fatalf("errno = %d, reference %q not printed: %s", faults[0].Errno, faults[0].SupportReference, stderr.String())
			}
		})
	}
}
