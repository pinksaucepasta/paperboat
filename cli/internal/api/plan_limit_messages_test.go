package api

import (
	"net/http"
	"strings"
	"testing"
)

// The plan-limit refusals (server ce8211a7) name the limit, the way out and the Billing link,
// and keep their codes for --json.
func TestPlanLimitRefusalsNameTheLimitAndTheWayOut(t *testing.T) {
	details := map[string]any{"kind": "machines", "plan": "free", "limit": float64(100), "used": float64(100), "billing_url": "https://console.example.test/billing"}
	machines := apiErrorMessageFor("machine_limit_reached", http.StatusConflict, details)
	if !strings.Contains(machines, "allows 100 machines") || !strings.Contains(machines, "pb machine revoke") || !strings.HasSuffix(machines, ": https://console.example.test/billing") {
		t.Fatalf("machines: %q", machines)
	}
	leases := apiErrorMessageFor("tunnel_limit_reached", http.StatusConflict, details)
	if !strings.Contains(leases, "allows 100 running tunnels") || !strings.Contains(leases, "each extra name on our domain counts as one") || !strings.Contains(leases, "Pause or stop one") || !strings.HasSuffix(leases, "https://console.example.test/billing") {
		t.Fatalf("temporary tunnels: %q", leases)
	}
	if bare := apiErrorMessageFor("tunnel_limit_reached", http.StatusConflict, nil); !strings.Contains(bare, "each extra name on our domain counts as one") {
		t.Fatalf("tunnels without details: %q", bare)
	}
	tunnelCeiling := apiErrorMessageFor("tunnel_limit_reached", http.StatusConflict, map[string]any{"limit": float64(100), "plan": "none"})
	if tunnelCeiling != "This server allows 100 running tunnels in one workspace; each extra name on our domain counts as one. Remove one you no longer use." {
		t.Fatalf("tunnels without billing: %q", tunnelCeiling)
	}
	names := apiErrorMessageFor("tunnel_names_limit_reached", http.StatusConflict, map[string]any{"used": float64(6)})
	if names != "You have 6 names reserved. Remove a tunnel or an extra name to add another." {
		t.Fatalf("tunnel names: %q", names)
	}
	if bare := apiErrorMessageFor("tunnel_names_limit_reached", http.StatusConflict, nil); bare != publicAPIMessages["tunnel_names_limit_reached"] || !strings.Contains(bare, "Remove a tunnel or an extra name") {
		t.Fatalf("tunnel names without details: %q", bare)
	}
	if bare := apiErrorMessageFor("machine_limit_reached", http.StatusConflict, nil); bare != publicAPIMessages["machine_limit_reached"] {
		t.Fatalf("without details: %q", bare)
	}
	terminals := apiErrorMessageFor("browser_terminal_limit_reached", http.StatusForbidden, details)
	if !strings.Contains(terminals, "allows 100 open browser terminals") || !strings.HasSuffix(terminals, "https://console.example.test/billing") {
		t.Fatalf("browser terminals: %q", terminals)
	}
	tcp := apiErrorMessageFor("raw_tunnels_limit_reached", http.StatusConflict, map[string]any{"limit": float64(1), "billing_url": "https://console.example.test/billing"})
	if !strings.Contains(tcp, "allows 1 TCP and UDP tunnels") || !strings.Contains(tcp, "own tunnel edge") || !strings.HasSuffix(tcp, "https://console.example.test/billing") {
		t.Fatalf("TCP and UDP tunnels: %q", tcp)
	}
	ceiling := apiErrorMessageFor("raw_tunnels_limit_reached", http.StatusConflict, map[string]any{"limit": float64(10000), "plan": "none"})
	if ceiling != "This server allows 10000 TCP and UDP tunnels in one workspace. Remove one you no longer use." {
		t.Fatalf("a server without billing: %q", ceiling)
	}
	free := apiErrorMessageFor("raw_tunnels_limit_reached", http.StatusConflict, map[string]any{"limit": float64(0), "plan": "free", "billing_url": "https://console.example.test/billing"})
	if free != RawTunnelsNeedPro+" Upgrade: https://console.example.test/billing" {
		t.Fatalf("TCP and UDP tunnels on Free: %q", free)
	}
	for _, code := range []string{"machine_limit_reached", "tunnel_limit_reached", "browser_terminal_limit_reached", "raw_tunnels_limit_reached", "tunnel_names_limit_reached"} {
		if (&APIError{Code: code}).PublicCode() != code {
			t.Fatalf("%s is not a public code", code)
		}
		if refused := AuthoredRefusal(http.StatusForbidden, code, details); refused == nil || refused.Code != code || !strings.Contains(refused.Message, "100") {
			t.Fatalf("%s refusal = %+v", code, refused)
		}
	}
	first := AuthoredRefusal(http.StatusForbidden, ConfirmEmailFirstCode, map[string]any{"email": "ada@example.test", "console_url": "https://console.example.test/auth/sign-in?reauth=1"})
	if first == nil || first.Error() != "Confirm your email first: sign in once with ada@example.test. Then try again. Sign in here: https://console.example.test/auth/sign-in?reauth=1" {
		t.Fatalf("an unconfirmed email: %v", first)
	}
	for _, email := range []any{nil, "", "ada\x1b[2J@example.test", "Ada <ada@example.test>"} {
		if bare := apiErrorMessageFor(ConfirmEmailFirstCode, http.StatusForbidden, map[string]any{"email": email}); bare != publicAPIMessages[ConfirmEmailFirstCode] {
			t.Fatalf("email %q: %q", email, bare)
		}
	}
	if AuthoredRefusal(http.StatusForbidden, "forbidden", details) != nil {
		t.Fatal("an unrelated code became a plan-limit refusal")
	}
}
