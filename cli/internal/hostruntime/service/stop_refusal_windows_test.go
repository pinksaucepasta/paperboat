//go:build windows

package service

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

// A service mid-transition answers Stop with 1052; uninstall and install send it again. Real refusals
// still end the stop.
func TestWindowsStopRefusalToleratesInvalidServiceControl(t *testing.T) {
	for _, err := range []error{windows.ERROR_INVALID_SERVICE_CONTROL, fmt.Errorf("stop: %w", windows.ERROR_INVALID_SERVICE_CONTROL),
		windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL, windows.ERROR_SERVICE_NOT_ACTIVE} {
		if !WindowsStopRefusalIsTransient(err) {
			t.Fatalf("%v treated as fatal", err)
		}
	}
	if WindowsStopRefusalIsTransient(windows.ERROR_ACCESS_DENIED) || WindowsStopRefusalIsTransient(errors.New("x")) {
		t.Fatal("a real failure was retried")
	}
}
