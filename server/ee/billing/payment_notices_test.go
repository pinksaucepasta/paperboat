package billing

import (
	"strings"
	"testing"
	"time"
)

func TestRenewalPaymentCopyNamesTeamPauseAndPersonalPlan(t *testing.T) {
	deadline := time.Date(2027, time.January, 12, 0, 0, 0, 0, time.UTC)
	personal := failedRenewalCopy("", false, true, deadline)
	if personal.body != "Payment failed. Pro stays until 12 January 2027, then this workspace is on Free until it is paid." {
		t.Fatalf("personal failure copy = %q", personal.body)
	}
	teamManager := failedRenewalCopy("Blue Team", true, true, deadline)
	if teamManager.body != "Payment for Blue Team failed. If it isn't paid by 12 January 2027, the team pauses: nobody can reach its machines and tunnels until then." {
		t.Fatalf("team owner failure copy = %q", teamManager.body)
	}
	teamAdmin := failedRenewalCopy("Blue Team", true, false, deadline)
	if !containsAll(teamAdmin.body, "Ask the owner or a billing admin to pay in Billing.", "machines and tunnels") {
		t.Fatalf("team admin failure copy = %q", teamAdmin.body)
	}
	paused := expiredRenewalCopy("Blue Team", true, true)
	if paused.body != "Blue Team is paused because its payment failed. Its machines and tunnels work again as soon as it is paid." {
		t.Fatalf("team pause copy = %q", paused.body)
	}
	if got := expiredRenewalCopy("", false, true).body; got != "Payment failed. This workspace is on Free until it is paid." {
		t.Fatalf("personal pause copy = %q", got)
	}
}

func containsAll(value string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(value, part) {
			return false
		}
	}
	return true
}
