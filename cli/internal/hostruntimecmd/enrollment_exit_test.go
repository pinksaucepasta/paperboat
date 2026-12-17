package hostruntimecmd

import (
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// G-08: `bootstrap --enroll-only` exited 1 for a spent token, the same as a crash, so the host child's supervisor
// offered the token again forever. A final refusal has its own code; a plain pb pair keeps exit 1.
func TestEnrollmentExitCode(t *testing.T) {
	enrollOnly := []string{"--enroll-only", "--server", "https://api.example.test"}
	for _, refusal := range []error{bootstrap.ErrEnrollmentTokenUsed, bootstrap.ErrEnrollmentTokenExpired,
		bootstrap.ErrEnrollmentTokenInvalid, bootstrap.ErrPairingPlatformUnsupported} {
		if got := enrollmentExitCode(enrollOnly, refusal); got != EnrollmentRefusedExitCode {
			t.Fatalf("%v: exit %d, want %d", refusal, got, EnrollmentRefusedExitCode)
		}
	}
	if got := enrollmentExitCode([]string{"--server", "https://api.example.test"}, bootstrap.ErrEnrollmentTokenUsed); got != 1 {
		t.Fatalf("pb pair's own bootstrap: exit %d, want 1", got)
	}
	if got := enrollmentExitCode(enrollOnly, fmt.Errorf("network: %w", errors.New("connection reset"))); got != 1 {
		t.Fatalf("a failure that may pass on retry: exit %d, want 1", got)
	}
}
