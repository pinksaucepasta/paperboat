package main

import (
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// supportLifts are the server's refusals only support can lift: the person needs the reference to ask.
var supportLifts = []string{"account_banned", "ip_blocked", "address_blocked", "sso_organization_conflict", "billing_reconciliation_required", "provider_outcome_unknown", "topup_amount_mismatch"}

// supportNeeded reports whether a failure is shown with its support reference. A refusal (a mistyped name, a machine that
// is offline, no permission, a plan's limit) and a network that does not answer say themselves what to do. --json always
// has the reference.
func supportNeeded(failure commandFailure, fault errorreport.Fault) bool {
	if remote, ok := failure.owner.(*api.APIError); ok && slices.Contains(supportLifts, remote.Code) {
		return true
	}
	return failure.kind != commandRejected && !fault.ExpectedOnly
}

// withSupportReference ends a failure line with its support reference. A reference that no server answer
// carried exists only on this computer (an install, a failure before any request), so the line also says how
// to send its details; a server-carried reference is already recorded on the server.
func withSupportReference(message, reference string, serverCarried bool) string {
	if reference == "" || strings.Contains(message, reference) {
		return message
	}
	message = sentence(message) + " Support reference: " + reference + "."
	if !serverCarried {
		message += " Run `pb bugreport` to send the details."
	}
	return message
}
