package runtime

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// A private route's probe rule carries the route id and generation: without them the edge's
// exact-assignment check refuses it and the route never becomes ready.
func TestPrivateRouteRuleCarriesTheRouteGenerationItsBindingChecks(t *testing.T) {
	rules := canonicalPrivateRouteRules([]control.RouteAssignment{{RouteID: "route_ptcp", Revision: 4, Kind: string(route.TunnelPrivateTCP)}})
	if len(rules) != 1 || rules[0].RouteGeneration != 4 || rules[0].RouteID != "route_ptcp" {
		t.Fatalf("private route rule = %+v, want route id route_ptcp and generation 4", rules)
	}
}
