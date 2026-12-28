package billing

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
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
	paused := expiredRenewalCopy("Blue Team", true, true, 0)
	if paused.body != "Blue Team is paused because its payment failed. Its machines and tunnels work again as soon as it is paid." {
		t.Fatalf("team pause copy = %q", paused.body)
	}
	if got := expiredRenewalCopy("", false, true, 0).body; got != "Pro ended because the payment failed. This workspace is on Free until it is paid." {
		t.Fatalf("personal pause copy = %q", got)
	}
	if _, got := paidRenewalCopy("Blue Team", true, false); got != "The payment for Blue Team went through. Nothing was interrupted." {
		t.Fatalf("team paid in grace copy = %q", got)
	}
	if _, got := paidRenewalCopy("Blue Team", true, true); got != "Payment for Blue Team succeeded. Its machines and tunnels work again." {
		t.Fatalf("team paid after pause copy = %q", got)
	}
	if _, got := paidRenewalCopy("", false, false); got != "Your payment went through. Pro stays active." {
		t.Fatalf("personal paid in grace copy = %q", got)
	}
	if _, got := paidRenewalCopy("", false, true); got != "Payment succeeded. Pro is active again." {
		t.Fatalf("personal paid after pause copy = %q", got)
	}
}

func TestRenewalPaymentCopyClipsLongTeamNamesWithinAnnouncementLimit(t *testing.T) {
	deadline := time.Date(2027, time.September, 30, 0, 0, 0, 0, time.UTC)
	for _, longName := range []string{strings.Repeat("A", 128), strings.Repeat("語", 42) + "Z"} {
		failed := failedRenewalCopy(longName, true, false, deadline)
		if n := utf8.RuneCountInString(failed.body); n > announcements.MaxBody {
			t.Fatalf("failed body length = %d > %d: %q", n, announcements.MaxBody, failed.body)
		}
		if !containsAll(failed.body, "30 September 2027", "Ask the owner or a billing admin to pay in Billing.") {
			t.Fatalf("failed body dropped date or instruction: %q", failed.body)
		}
		if len(longName) == 128 && !strings.Contains(failed.body, "…") {
			t.Fatalf("128-char name was not clipped: %q", failed.body)
		}
		paused := expiredRenewalCopy(longName, true, false, 0)
		if n := utf8.RuneCountInString(paused.body); n > announcements.MaxBody {
			t.Fatalf("paused body length = %d > %d: %q", n, announcements.MaxBody, paused.body)
		}
		if !containsAll(paused.body, "Ask the owner or a billing admin to pay in Billing.") {
			t.Fatalf("paused body dropped instruction: %q", paused.body)
		}
		_, paid := paidRenewalCopy(longName, true, false)
		if n := utf8.RuneCountInString(paid); n > announcements.MaxBody {
			t.Fatalf("paid body length = %d > %d: %q", n, announcements.MaxBody, paid)
		}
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
