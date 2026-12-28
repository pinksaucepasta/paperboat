package edgehttp

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type hostDecisionsAuthority struct{ publicTCPAuthorityFixture }

func (a *hostDecisionsAuthority) SnapshotForHost(ctx context.Context, host string) ([]connectorprotocol.IngressDecision, error) {
	return a.Snapshot(ctx)
}

// A TLS passthrough name the authority cannot serve closes the visitor before any byte: the reason is what the
// edge_tls_visitor_closed line says.
func TestResolveHostNamesWhyATLSNameIsClosed(t *testing.T) {
	const host = "11111111-1111-4111-8111-111111111111.tunnels.example.test"
	decision := publicTCPListenerDecision(443, "listener_tls_443")
	decision.Binding.Protocol, decision.Binding.Entry = "tls", ""
	expired := decision
	expired.IssuedAt, expired.ExpiresAt = time.Now().UTC().Add(-11*time.Second), time.Now().UTC().Add(-time.Second)
	for name, test := range map[string]struct {
		decision connectorprotocol.IngressDecision
		https    bool
		reason   string
	}{
		"expired":       {expired, false, "tls_decision_invalid"},
		"also an https": {decision, true, "tls_name_conflict"},
		"served":        {decision, false, ""},
	} {
		authority := &hostDecisionsAuthority{}
		authority.set(test.decision)
		listener := &SharedTLSListener{ctx: t.Context(), authority: authority, httpsHostname: func(string) bool { return test.https }}
		adm, ok := listener.resolveHost(t.Context(), host)
		if ok != (test.reason == "") || adm.refused != test.reason || !ok && adm.routeID != decision.Binding.RouteID {
			t.Fatalf("%s: ok=%v refused=%q route=%q", name, ok, adm.refused, adm.routeID)
		}
	}
}
