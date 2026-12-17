package hostruntimecmd

import (
	"slices"
	"testing"
)

// pb login adds --yes --account for its own account only from an elevated pb: an unelevated pb's UAC re-run refuses
// --yes (runWindowsPairInstall) and asks in its administrator window instead.
func TestLoginOwnerArgumentsOnlyWhenElevated(t *testing.T) {
	original, parent := windowsProcessElevated, windowsParentElevated
	t.Cleanup(func() { windowsProcessElevated, windowsParentElevated = original, parent })
	windowsProcessElevated, windowsParentElevated = func() bool { return true }, func() bool { return true }
	if got := LoginOwnerArguments("user_x"); !slices.Equal(got, []string{"--yes", "--account", "user_x"}) {
		t.Fatalf("elevated: %v", got)
	}
	if got := LoginOwnerArguments(""); got != nil {
		t.Fatalf("no account: %v", got)
	}
	windowsParentElevated = func() bool { return false }
	if got := LoginOwnerArguments("user_x"); got != nil {
		t.Fatalf("a UAC re-run (standard parent): %v", got)
	}
	windowsProcessElevated = func() bool { return false }
	if got := LoginOwnerArguments("user_x"); got != nil {
		t.Fatalf("unelevated: %v", got)
	}
}
