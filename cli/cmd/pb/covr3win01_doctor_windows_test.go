//go:build windows

package main

import "testing"

// A service name containing a NUL cannot be encoded for the service manager and must report "invalid" before the
// manager is touched (hence the nil manager).
func TestCovR3Win01WindowsServiceStateInvalidName(t *testing.T) {
	if got := windowsServiceState(nil, "covr3win01\x00bad"); got != "invalid" {
		t.Fatalf("windowsServiceState(NUL name) = %q, want %q", got, "invalid")
	}
}
