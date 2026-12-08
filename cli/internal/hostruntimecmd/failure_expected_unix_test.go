//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"slices"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// finishedAs is the codes finishRuntimeCommand reports for err: command_failed is observed only,
// unexpected_cli_failure is sent as an exception.
func finishedAs(t *testing.T, operation string, err error) []string {
	t.Helper()
	var codes []string
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { codes = append(codes, fault.Code) })
	defer restore()
	if code := finishRuntimeCommand(t.Context(), operation, io.Discard, err, 1); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	return codes
}

// GO-3A, GO-39, GO-4T: expected endings are observed; the same endings with a fault beside them are still sent.
func TestExpectedRuntimeFailuresAreObservedNotCaptured(t *testing.T) {
	missingSudo := sudoRefusal("Installing", &fs.PathError{Op: "fork/exec", Path: "/usr/bin/sudo", Err: syscall.ENOENT}, "")
	notAllowed := sudoRefusal("Installing", &exec.ExitError{}, "user is not in the sudoers file")
	fault := errors.New("independent failure")
	for name, test := range map[string]struct {
		operation string
		err       error
	}{
		"signal stop":           {"hostd", runtimeFailure("hostd was stopped while it served this machine", errHostdStoppedServing)},
		"parked signal stop":    {"hostd", runtimeFailure("hostd was stopped while parked", errHostdStoppedServing)},
		"already enrolled":      {"bootstrap", errAlreadyEnrolled},
		"sudo missing":          {"bootstrap", &installationStageError{Stage: "service_install", Cause: missingSudo}},
		"sudo not allowed":      {"bootstrap", &installationStageError{Stage: "service_install", Cause: notAllowed}},
		"sudo refused twice":    {"bootstrap", KeepInstallFailureOwner(notAllowed, notAllowed)},
		"sudo, nothing to undo": {"bootstrap", errors.Join(missingSudo, nil)},
	} {
		if codes := finishedAs(t, test.operation, test.err); !slices.Equal(codes, []string{"command_failed"}) {
			t.Errorf("%s: reported %v, want observed only", name, codes)
		}
	}
	for name, test := range map[string]struct {
		operation string
		err       error
	}{
		"stop and a failed drain":   {"hostd", runtimeFailure("hostd was stopped while it served this machine", errHostdStoppedServing, fault)},
		"listener stopped":          {"hostd", runtimeFailure("hostd lifecycle listener stopped", fault)},
		"enrolled and a fault":      {"bootstrap", errors.Join(errAlreadyEnrolled, fault)},
		"sudo and a failed cleanup": {"bootstrap", errors.Join(missingSudo, fault)},
		"install step failed":       {"bootstrap", &installationStageError{Stage: "service_install", Cause: runtimeFailure("installing failed", &exec.ExitError{})}},
	} {
		if codes := finishedAs(t, test.operation, test.err); !slices.Equal(codes, []string{"unexpected_cli_failure"}) {
			t.Errorf("%s: reported %v, want captured", name, codes)
		}
	}
}
