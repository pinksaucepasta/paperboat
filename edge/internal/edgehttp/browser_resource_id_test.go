package edgehttp

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// A private tunnel on its machine's runtime carrier authorizes with the tunnel's id, not the carrier's
// route id, which the server refuses (selector_mismatch).
func TestBrowserAuthorizeUsesTheTunnelNotItsCarrier(t *testing.T) {
	if got := browserResourceID(route.RouteRule{TunnelID: "route_runtime_carrier", ResourceID: "tunnel_owner"}); got != "tunnel_owner" {
		t.Fatalf("runtime-carried tunnel resource = %q, want the tunnel", got)
	}
	if got := browserResourceID(route.RouteRule{TunnelID: "tunnel_publication"}); got != "tunnel_publication" {
		t.Fatalf("tunnel resource = %q, want its publication", got)
	}
}
