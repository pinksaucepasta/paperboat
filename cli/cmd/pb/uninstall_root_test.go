package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The guard's purge runs before the installation is removed (its macOS and Windows state, which records what to
// undo, lives in the state directory uninstall deletes), and a failed purge removes nothing else.
func TestRootUninstallPurgesTheMachineGuardFirst(t *testing.T) {
	var calls []string
	purge := func(context.Context) error { calls = append(calls, "purge"); return nil }
	uninstall := func(context.Context) error { calls = append(calls, "uninstall"); return nil }
	if err := uninstallGuardFirst(t.Context(), purge, uninstall); err != nil || strings.Join(calls, ",") != "purge,uninstall" {
		t.Fatalf("calls %q, err %v", calls, err)
	}
	calls = nil
	failure := errors.New("machine guard trust: ownership conflict")
	failing := func(context.Context) error { calls = append(calls, "purge"); return failure }
	err := uninstallGuardFirst(t.Context(), failing, uninstall)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "run pb uninstall again") || strings.Join(calls, ",") != "purge" {
		t.Fatalf("calls %q, err %v", calls, err)
	}
}
