package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// GO-N: the whole command. pb daemon --foreground (paperboatd) reports its own failed start, once and with the real
// cause; a refusal is only observed, and pb's final classifier adds nothing for the exit status. paperboatd never
// starts its children from a test binary: they are this executable and would run the suite again (it hung CI).
func TestAForegroundStartFailureIsReportedOnce(t *testing.T) {
	for _, test := range []struct {
		name     string
		local    string // the test-local state root (statedir.Base lives under it)
		code     string
		errno    syscall.Errno
		refusal  string
		noSystem bool
		token    string
	}{
		{name: "state cannot be prepared", local: strings.Repeat("x", 300), code: "unexpected_cli_failure", errno: syscall.ENAMETOOLONG},
		{name: "not enrolled, no token", local: "state", code: "command_failed", refusal: "PAPERBOAT_ENROLLMENT_CREDENTIAL", noSystem: true},
		{name: "children never start from a test binary", local: "state", code: "command_failed", refusal: "test binary", noSystem: true, token: "pbe_test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(localtestroot.EnvName, filepath.Join(home, test.local))
			t.Setenv("PAPERBOAT_CONTROL_URL", "https://control.example.invalid")
			for _, key := range []string{"PAPERBOAT_RUNTIME_STATE_ROOT", "PAPERBOAT_WORKSPACE", "PAPERBOAT_ENROLLMENT_CREDENTIAL", "PAPERBOAT_MACHINE_ID", "PB_RECIPE", usermode.Env} {
				t.Setenv(key, "")
			}
			t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", test.token)
			restoreNoSystemd := hostruntimecmd.NoSystemd
			t.Cleanup(func() { hostruntimecmd.NoSystemd = restoreNoSystemd })
			hostruntimecmd.NoSystemd = func() bool { return test.noSystem }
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
			if test.refusal != "" && os.Geteuid() != 0 && !strings.Contains(stderr.String(), test.refusal) {
				t.Fatalf("refusal not printed: %s", stderr.String())
			}
		})
	}
}
