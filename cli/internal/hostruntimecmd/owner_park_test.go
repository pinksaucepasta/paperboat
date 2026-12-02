//go:build darwin || linux || windows

package hostruntimecmd

import (
	"errors"
	"testing"
)

// G-09/G-27: hostd's owner mode switch exits with the restart code (no failure report, no SCM 7031 on Windows);
// a switch joined with any other failure (a failed re-exec, a cleanup error) stays a failure.
func TestOwnerSwitchIsARestartNotAFailure(t *testing.T) {
	for _, err := range []error{errHostdOwnerStopped, errHostdOwnerStarted} {
		if !isHostdOwnerSwitch(err) {
			t.Errorf("%v is not treated as the owner's mode switch", err)
		}
		if isHostdOwnerSwitch(errors.Join(err, errors.New("re-exec failed"))) {
			t.Errorf("%v joined with a failure is treated as a plain switch", err)
		}
	}
	if isHostdOwnerSwitch(errors.New("other")) || isHostdOwnerSwitch(nil) {
		t.Error("an unrelated exit is treated as the owner's mode switch")
	}
}
