package api

import (
	"net/http"
	"strings"
	"testing"
)

// A public link the server marks signin_required_free gets one line naming the browser sign-in and the upgrade page;
// any other effective access prints nothing, and an upgrade URL that is not http(s) is dropped.
func TestFreeBrowserGateLine(t *testing.T) {
	line := FreeBrowserGateLine("signin_required_free", "https://console.example.test/billing")
	if !strings.Contains(line, "browser visitors sign in first") || !strings.HasSuffix(line, ": https://console.example.test/billing") {
		t.Fatalf("gated line = %q", line)
	}
	if got := FreeBrowserGateLine("signin_required_free", "javascript:alert(1)"); strings.Contains(got, "javascript") || got == "" {
		t.Fatalf("unsafe upgrade URL = %q", got)
	}
	for _, access := range []string{"", "public", "private", "team"} {
		if got := FreeBrowserGateLine(access, "https://console.example.test/billing"); got != "" {
			t.Fatalf("%q printed %q", access, got)
		}
	}
}

// Setting a fully public audience on Free names the upgrade page, not a raw refusal.
func TestBrowserPublicNeedsProNamesTheUpgradePage(t *testing.T) {
	got := apiErrorMessageFor("browser_public_needs_pro", http.StatusConflict, map[string]any{"plan": "free", "billing_url": "https://console.example.test/billing"})
	if !strings.HasPrefix(got, BrowserPublicNeedsPro) || !strings.HasSuffix(got, "Upgrade: https://console.example.test/billing") {
		t.Fatalf("message = %q", got)
	}
	if got := apiErrorMessageFor("browser_public_needs_pro", http.StatusConflict, map[string]any{"plan": "free"}); got != BrowserPublicNeedsPro {
		t.Fatalf("without a billing URL = %q", got)
	}
}
