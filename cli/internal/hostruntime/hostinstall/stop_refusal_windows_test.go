//go:build windows

package hostinstall

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

// GO-4J: an activator mid-transition answers Stop with 1052 ERROR_INVALID_SERVICE_CONTROL; uninstall failed on it
// instead of sending the stop again on the next turn.
func TestWindowsStopRefusalToleratesInvalidServiceControl(t *testing.T) {
	for _, err := range []error{windows.ERROR_INVALID_SERVICE_CONTROL, fmt.Errorf("stop: %w", windows.ERROR_INVALID_SERVICE_CONTROL), windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL} {
		if !windowsStopRefusalIsTransient(err) {
			t.Fatalf("%v treated as fatal", err)
		}
	}
	if windowsStopRefusalIsTransient(windows.ERROR_ACCESS_DENIED) || windowsStopRefusalIsTransient(errors.New("x")) {
		t.Fatal("a real failure was retried")
	}
}
