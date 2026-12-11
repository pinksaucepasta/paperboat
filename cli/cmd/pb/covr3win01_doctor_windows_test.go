//go:build windows

package main

import "testing"

// The one unit-testable branch of windowsServiceState (doctor_managed_ssh_windows.go:54-58): a service name
// containing a NUL cannot be encoded for SCM and must report "invalid" before the manager is ever touched
// (hence the nil manager here). The remaining states need a real SCM and stay golden-E2E rows.
// Mutation: returning "unavailable" at :57, or deleting the UTF16PtrFromString check at :55-58 (which then
// dereferences the nil manager at :59), fails this test.
func TestCovR3Win01WindowsServiceStateInvalidName(t *testing.T) {
	if got := windowsServiceState(nil, "covr3win01\x00bad"); got != "invalid" {
		t.Fatalf("windowsServiceState(NUL name) = %q, want %q", got, "invalid")
	}
}
