package ingressprojection

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
)

func projectionFixture(now time.Time) wire.IngressDecision {
	return wire.IngressDecision{Binding: wire.IngressBinding{AccountID: "account_1", EnvironmentID: "environment_1", TunnelID: "tunnel_1", ResourceGeneration: 3, RouteID: "route_1", RouteGeneration: 4, HostID: "machine_1", InstallationGeneration: 5, Protocol: "http", Hostname: "app.example.com", PathPrefix: "/", OriginScheme: "http", OriginAddress: "localhost:3000", TLSVerification: "not_applicable"}, PolicyGeneration: 3, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_12345678", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 6, ConfigGeneration: 7, AssignmentGeneration: 8, ExpiresAt: now.Add(10 * time.Second)}
}

func TestIngressProjectionPreservesExactAuthority(t *testing.T) {
	now := time.Now().UTC()
	d := projectionFixture(now)
	if err := completeIngressProjection(&d, now); err != nil {
		t.Fatal(err)
	}
	b := d.Binding
	if b.OriginAddress != "127.0.0.1:3000" || b.TargetID != b.RouteID || b.TargetGeneration != 4 || b.PublicationID != b.RouteID || b.PublicationGeneration != 4 || d.PolicyGeneration != 3 || b.InstallationGeneration != 5 || d.AssignmentGeneration != 8 {
		t.Fatalf("authority mapping incorrect: %+v", d)
	}
	next := projectionFixture(now)
	if err := completeIngressProjection(&next, now); err != nil {
		t.Fatal(err)
	}
	if d.DecisionID == next.DecisionID {
		t.Fatal("refresh reused decision identifier")
	}
}

func TestIngressProjectionRejectsInvalidTargetAndExpiry(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name   string
		mutate func(*wire.IngressDecision)
	}{
		{"remote target", func(d *wire.IngressDecision) { d.Binding.OriginAddress = "192.0.2.1:3000" }},
		{"dns target", func(d *wire.IngressDecision) { d.Binding.OriginAddress = "origin.example.com:3000" }},
		{"typed metadata target of a service", func(d *wire.IngressDecision) {
			d.Binding.OriginAddress, d.Binding.ServiceID = "169.254.169.254:80", "pn_nas"
		}},
		{"expired", func(d *wire.IngressDecision) { d.ExpiresAt = now }},
		{"excessive authority", func(d *wire.IngressDecision) { d.ExpiresAt = now.Add(time.Minute) }},
		{"missing generation", func(d *wire.IngressDecision) { d.Binding.RouteGeneration = 0 }},
		{"pinned TLS without a pin", func(d *wire.IngressDecision) {
			d.Binding.OriginScheme = "https"
			d.Binding.TLSVerification = "pinned"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := projectionFixture(now)
			tc.mutate(&d)
			if completeIngressProjection(&d, now) == nil {
				t.Fatal("invalid authority accepted")
			}
		})
	}
	d := projectionFixture(now)
	d.Binding.OriginAddress = "[::1]:443"
	d.Binding.OriginScheme = "https"
	d.Binding.TLSVerification = "custom_ca"
	d.Binding.TLSCASHA256 = strings.Repeat("ab", 32)
	d.Binding.TLSServerName = "origin.example.com"
	if err := completeIngressProjection(&d, now); err != nil {
		t.Fatal(err)
	}
	if d.Binding.TLSCASHA256 != strings.Repeat("ab", 32) || d.Binding.TLSServerName != "origin.example.com" {
		t.Fatal("TLS policy changed")
	}
}

// The way to another device opens only for a published service's own address.
func TestIngressProjectionOpensAnotherDeviceAsAService(t *testing.T) {
	now := time.Now().UTC()
	for _, address := range []string{"192.168.31.20:8443", "[fd00::20]:8443", "nas.example.test:8443"} {
		d := projectionFixture(now)
		d.Binding.OriginAddress, d.Binding.ServiceID = address, "pn_nas"
		if err := completeIngressProjection(&d, now); err != nil || d.Binding.OriginAddress != address {
			t.Errorf("%s: %q, %v", address, d.Binding.OriginAddress, err)
		}
	}
}

func TestIngressProjectionRejectsUnscopedSelectors(t *testing.T) {
	source := SQLIngressSource{}
	if _, err := source.Edge(context.Background(), "", ""); err == nil {
		t.Fatal("empty edge accepted")
	}
}

func TestIngressProjectionPreservesAliasPublicationFence(t *testing.T) {
	now := time.Now().UTC()
	decision := projectionFixture(now)
	decision.Binding.Hostname = "alias.example.test"
	decision.Binding.PublicationID = "domain_alias"
	decision.Binding.PublicationGeneration = 76
	if err := completeIngressProjection(&decision, now); err != nil {
		t.Fatal(err)
	}
	if decision.Binding.PublicationID != "domain_alias" || decision.Binding.PublicationGeneration != 76 || decision.Binding.TargetID != decision.Binding.RouteID || decision.Binding.TargetGeneration != decision.Binding.RouteGeneration {
		t.Fatalf("alias authority replaced with route authority: %+v", decision.Binding)
	}
}

func TestThrottleRequiresExactExpectedResult(t *testing.T) {
	resets := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if th, ok := throttleOf(&accountingauthority.ThrottledError{Workspace: "personal:a", ResetsAt: resets}); !ok || !th.ResetsAt.Equal(resets) || th.Workspace != "personal:a" {
		t.Fatalf("typed throttle = %v %v, want its workspace and reset time", th, ok)
	}
	if _, ok := throttleOf(errors.Join(&accountingauthority.ThrottledError{}, syscall.EIO)); ok {
		t.Fatal("mixed throttle and operational failure was treated as an expected throttle")
	}
	if _, ok := throttleOf(syscall.EIO); ok {
		t.Fatal("operational failure was treated as a throttle")
	}
}
