package usermode

import "testing"

// The variable never turns user mode on for Windows, elevated or not.
func TestNoUserModeOnWindows(t *testing.T) {
	t.Setenv(Env, "1")
	t.Setenv("XDG_STATE_HOME", `C:\Users\Public\attacker`)
	if Enabled() || ForegroundChild() || Declared() {
		t.Fatalf("user mode on Windows: Enabled=%t ForegroundChild=%t Declared=%t", Enabled(), ForegroundChild(), Declared())
	}
}
