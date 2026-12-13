package adminclient

import "testing"

// ExitCode passes the stored code through unchanged, including values main then range-checks;
// it is reached through the error value, as main does via the ExitCode interface.
func TestCovR2MiscRerunExitExitCode(t *testing.T) {
	for _, code := range []int{-1, 0, 1, 7, 42, 203, 255, 300} {
		if got := (RerunExit{Code: code}).ExitCode(); got != code {
			t.Fatalf("RerunExit{Code: %d}.ExitCode() = %d", code, got)
		}
	}
	var err error = RerunExit{Code: 7}
	exit, ok := err.(interface{ ExitCode() int })
	if !ok || exit.ExitCode() != 7 {
		t.Fatalf("RerunExit through error does not carry exit code 7 (ok=%t)", ok)
	}
}
