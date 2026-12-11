package installsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// inputFailure's contract: the error is ErrInput (the file is not a Paperboat build, refuse it) and still
// carries the local cause (a cancelled or expired inspection is a retryable failure, not a refusal).
func TestCovHostInstBInputFailureWrapsErrInputAndCause(t *testing.T) {
	if err := inputFailure(nil); err != nil {
		t.Fatalf("inputFailure(nil) = %v, want nil", err)
	}

	covHostInstBCause := errors.New("covhostinstb cause")
	for _, tc := range []struct {
		name  string
		cause error
		not   error
	}{
		{"cancelled", context.Canceled, context.DeadlineExceeded},
		{"deadline", context.DeadlineExceeded, context.Canceled},
		{"sentinel", covHostInstBCause, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := inputFailure(tc.cause)
			if err == nil {
				t.Fatal("inputFailure(cause) = nil, want ErrInput wrapping the cause")
			}
			if !errors.Is(err, ErrInput) {
				t.Fatalf("inputFailure(%v) = %v, want errors.Is ErrInput", tc.cause, err)
			}
			if !errors.Is(err, tc.cause) {
				t.Fatalf("inputFailure(%v) = %v, want errors.Is the cause", tc.cause, err)
			}
			if errors.Is(err, tc.not) {
				t.Fatalf("inputFailure(%v) = %v, must not also match %v", tc.cause, err, tc.not)
			}
			if err.Error() != ErrInput.Error() {
				t.Fatalf("inputFailure(%v).Error() = %q, want exactly ErrInput's %q", tc.cause, err.Error(), ErrInput.Error())
			}
		})
	}

	if got := (inputError{}).Unwrap(); len(got) != 1 || got[0] != ErrInput {
		t.Fatalf("inputError with no cause Unwrap() = %v, want exactly [ErrInput]", got)
	}
	if got := (inputError{cause: covHostInstBCause}).Unwrap(); len(got) != 2 || got[0] != ErrInput || got[1] != covHostInstBCause {
		t.Fatalf("inputError with a cause Unwrap() = %v, want [ErrInput cause]", got)
	}
}

// A context cancelled before inspection refuses the candidate as ErrInput wrapping context.Canceled and
// never executes it: the marker only the probe run writes must stay absent.
func TestCovHostInstBInspectCandidateWithACancelledContext(t *testing.T) {
	root := t.TempDir()
	binary := buildPaperboatFixture(t, root, "pb", runtime.GOOS, runtime.GOARCH)
	marker := filepath.Join(root, "covhostinstb-executed")
	t.Setenv("PB_INSPECT_MARKER", marker)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source, err := InspectCandidate(ctx, binary)
	if err == nil || !errors.Is(err, ErrInput) || !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled inspection error = %v, want ErrInput wrapping context.Canceled", err)
	}
	if source != (Source{}) {
		t.Fatalf("cancelled inspection source = %+v, want zero", source)
	}
	if err.Error() != ErrInput.Error() {
		t.Fatalf("cancelled inspection error text = %q, want exactly ErrInput's %q", err.Error(), ErrInput.Error())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled inspection executed the candidate: marker stat err = %v", err)
	}
}
