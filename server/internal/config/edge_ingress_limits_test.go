package config

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
)

// Without billing every plan's setting is the most there is, and what the edges are sent stays valid.
func TestWithoutPlansIncludesEverything(t *testing.T) {
	c := Default().WithoutPlans()
	if err := c.EdgeIngressLimits.Validate(); err != nil || c.EdgeIngressLimits.FreeRequests != (edgelimits.FreeRequests{}) || c.EdgeIngressLimits.Account != edgelimits.Default().Account {
		t.Fatalf("edge limits = %+v, %v", c.EdgeIngressLimits, err)
	}
	b := c.Business
	if !c.Billing.Limits.NoPlans || c.Billing.FairUse.RelayMbitPaid != 0 || b.AuditRetentionFree != b.AuditRetentionTeam || b.FlowRetentionFree != b.FlowRetentionTeam || b.validate() != nil {
		t.Fatalf("limits = %+v, business = %+v", c.Billing, b)
	}
}

// Edge ingress limits come from one config field, default to edgelimits.Default(), and are validated at startup.
func TestEdgeIngressLimitsDefaultAndValidation(t *testing.T) {
	c := Default()
	if c.EdgeIngressLimits != edgelimits.Default() {
		t.Fatalf("default ingress limits = %+v", c.EdgeIngressLimits)
	}
	c.EdgeIngressLimits.Publication.BytesPerSecond = -1
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "edge_ingress_limits") {
		t.Fatalf("invalid ingress limits accepted: %v", err)
	}
}
