package api

import "testing"

// pb send to a teammate whose inbox accepts at once was refused with "machine was not found": the request did not name
// the team the machine was found in, so the server looked for a machine of the sender's own.
func TestASendNamesItsWorkspace(t *testing.T) {
	if got, err := WorkspaceRequestPath("my-team", "/v1/sends/prepare"); err != nil || got != "/v1/sends/prepare?workspace=my-team" {
		t.Fatalf("path=%q err=%v", got, err)
	}
}
