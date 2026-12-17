package daemoncmd

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// G-08: the host child exited 1 after a spent token, so paperboatd could not tell a final refusal from a crash.
func TestHostChildExitsWithTheEnrollmentRefusal(t *testing.T) {
	joined := errors.Join(&hostComponentError{name: "hostd", err: exitCodeError{code: hostruntimecmd.EnrollmentRefusedExitCode}},
		&hostComponentError{name: "config sync", err: context.Canceled})
	var exit exitCodeError
	if !errors.As(hostChildExit(joined), &exit) || exit != (exitCodeError{code: hostruntimecmd.EnrollmentRefusedExitCode}) {
		t.Fatalf("got %v, want the refusal's exit code alone", hostChildExit(joined))
	}
	crash := errors.Join(&hostComponentError{name: "hostd", err: exitCodeError{code: 1}})
	if hostChildExit(crash) != crash {
		t.Fatal("any other failure must stay as it was")
	}
}
