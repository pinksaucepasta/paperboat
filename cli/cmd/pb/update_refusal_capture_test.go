package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Restores main 15fc66e584 TestUpdateStatusRefusalIsNotCapturedAsASetupFailure (GO-46): the service not running, or an
// update that needs another account, is the command's own refusal and is not sent as a setup failure; an update the
// service ran and failed still is.
func TestUpdateStatusRefusalIsNotCapturedAsASetupFailure(t *testing.T) {
	for name, cause := range map[string]error{
		"service not running": adminapi.ErrUnavailable,
		"needs an admin":      &adminapi.RoleError{Need: adminapi.RoleAdmin, Message: "needs an administrator"},
	} {
		failure := classifyCommandFailure(&adminclient.Refusal{Message: "refused.", Cause: cause})
		if failure.kind != commandRejected || capturesSetupFailure(failure.kind, "update", failure.owner) {
			t.Errorf("%s: kind=%v captured=%v, want a refusal that is not captured", name, failure.kind, capturesSetupFailure(failure.kind, "update", failure.owner))
		}
	}
	failed := classifyCommandFailure(&adminclient.Refusal{Message: "Staging failed.", Cause: &adminapi.Error{Code: adminapi.CodeFailed, Message: "staging failed"}})
	if !capturesSetupFailure(failed.kind, "update", failed.owner) {
		t.Fatal("an update the service ran and failed is no longer captured")
	}
}
