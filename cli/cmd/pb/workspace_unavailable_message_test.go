package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// P-03: `pb --workspace <not yours> machine list` said only "You do not have permission to perform this action"; the
// refusal names the workspace that was given and how to get back.
func TestWorkspaceUnavailableNamesTheWorkspace(t *testing.T) {
	for _, code := range []string{"workspace_unavailable", "invalid_workspace"} {
		refusal := &api.APIError{Status: http.StatusForbidden, Code: code, Workspace: "team-not-mine"}
		err := &api.WorkspaceAccessError{Workspace: "team-not-mine", Err: refusal}
		got := commandFailureMessage(err, classifyCommandFailure(err))
		if !strings.Contains(got, `"team-not-mine"`) || !strings.Contains(got, "`pb switch` to list available workspaces") || strings.Contains(got, "permission") {
			t.Fatalf("%s: message %q does not name the workspace", code, got)
		}
	}
	// Without the workspace (an unscoped client) the code's own text stays.
	refusal := &api.APIError{Status: http.StatusForbidden, Code: "workspace_unavailable"}
	if got := commandFailureMessage(refusal, classifyCommandFailure(refusal)); !strings.Contains(got, "The selected workspace is unavailable.") {
		t.Fatalf("unscoped message %q", got)
	}
}
