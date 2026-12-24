package server

import "testing"

// History reaches back further than anything shared access may reveal.
func TestOnlyTheOwnerMayAskForHistory(t *testing.T) {
	request := terminalRequest{Action: "history"}
	if !browserTerminalActionAllowed(TerminalRoleOwner, request) {
		t.Error("the owner's browser is refused")
	}
	for _, role := range []TerminalRole{TerminalRoleViewer, TerminalRoleInteractive, ""} {
		if browserTerminalActionAllowed(role, request) || sharedTerminalActionAllowed(role, request) {
			t.Errorf("role %q may read history", role)
		}
	}
}
