package ownedpaths

import "testing"

// TestDiagnosticsRecordsAreOwned: pb doctor reads last-setup-failure.json, so a copy left by uninstall would report
// an old failure on the next fresh install (golden G-21/G-25 macOS). Every diagnostics record pb writes is owned.
func TestDiagnosticsRecordsAreOwned(t *testing.T) {
	diag, ok := ForRoot("/x/Paperboat").Child("state")
	if !ok {
		t.Fatal("state not owned")
	}
	if diag, ok = diag.Child("diagnostics"); !ok {
		t.Fatal("diagnostics not owned")
	}
	for _, name := range []string{"last-setup-failure.json", ".last-setup-failure.json123", "last-unexpected-failure.txt", "sentry-flood.json"} {
		if _, ok := diag.Child(name); !ok {
			t.Errorf("%s is not owned; pb uninstall would leave it", name)
		}
	}
}
