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
	previews := apiErrorMessageFor("preview_limit_reached", http.StatusConflict, details)
	if !strings.Contains(previews, "allows 100 running previews and tunnels") || !strings.Contains(previews, "Stop one") || !strings.HasSuffix(previews, "https://console.example.test/billing") {
		t.Fatalf("previews: %q", previews)
	}
	if bare := apiErrorMessageFor("machine_limit_reached", http.StatusConflict, nil); bare != publicAPIMessages["machine_limit_reached"] {
		t.Fatalf("without details: %q", bare)
	}
	terminals := apiErrorMessageFor("browser_terminal_limit_reached", http.StatusForbidden, details)
	if !strings.Contains(terminals, "allows 100 open browser terminals") || !strings.HasSuffix(terminals, "https://console.example.test/billing") {
		t.Fatalf("browser terminals: %q", terminals)
	}
	tcp := apiErrorMessageFor("public_tcp_limit_reached", http.StatusConflict, map[string]any{"limit": float64(1), "billing_url": "https://console.example.test/billing"})
	if !strings.Contains(tcp, "allows 1 public TCP tunnels") || !strings.Contains(tcp, "own tunnel edge") || !strings.HasSuffix(tcp, "https://console.example.test/billing") {
		t.Fatalf("public TCP: %q", tcp)
	}
	free := apiErrorMessageFor("public_tcp_limit_reached", http.StatusConflict, map[string]any{"limit": float64(0), "plan": "free", "billing_url": "https://console.example.test/billing"})
	if !strings.HasPrefix(free, strings.TrimSuffix(PublicTCPNeedsPro, ".")) || !strings.Contains(free, "self-hosted edges have no plan limits") || !strings.Contains(free, "pb resolve <machine>") || !strings.HasSuffix(free, "https://console.example.test/billing") {
		t.Fatalf("public TCP on Free: %q", free)
	}
	udp := apiErrorMessageFor("public_udp_limit_reached", http.StatusConflict, map[string]any{"limit": float64(10), "billing_url": "https://console.example.test/billing"})
	if !strings.Contains(udp, "allows 10 public UDP tunnels") || !strings.Contains(udp, "own tunnel edge") {
		t.Fatalf("public UDP: %q", udp)
	}
	freeUDP := apiErrorMessageFor("public_udp_limit_reached", http.StatusConflict, map[string]any{"limit": float64(0), "plan": "free"})
	if freeUDP != PublicUDPNeedsPro {
		t.Fatalf("public UDP on Free: %q", freeUDP)
	}
	for _, code := range []string{"machine_limit_reached", "preview_limit_reached", "browser_terminal_limit_reached", "public_tcp_limit_reached", "public_udp_limit_reached"} {
		if (&APIError{Code: code}).PublicCode() != code {
			t.Fatalf("%s is not a public code", code)
		}
		if refused := PlanLimitRefusal(http.StatusForbidden, code, details); refused == nil || refused.Code != code || !strings.Contains(refused.Message, "allows 100") {
			t.Fatalf("%s refusal = %+v", code, refused)
		}
	}
	if PlanLimitRefusal(http.StatusForbidden, "forbidden", details) != nil {
		t.Fatal("an unrelated code became a plan-limit refusal")
	}
}
