//go:build linux || darwin || windows

package machineguard

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// covGuardNetGatewayLease is one connection's owned HTTPS gateway listener, the
// prerequisite replaceAliases demands before it will record browser aliases.
func covGuardNetGatewayLease(conn controlConn, uid string) *guardedLease {
	return &guardedLease{hostname: splitdns.BrowserGatewayHostname, ip: splitdns.BrowserGatewayIP, port: 443, uid: uid, owner: conn}
}

// With the gateway routed by uid (gatewayRouting), alias conflicts are scoped
// to the OS user's namespace: another user's alias with the same name is
// independent, but a second connection of the same user conflicts with the
// first connection's alias. sameNamespace is that boundary.
func TestCovGuardNetSameNamespaceAliasConflict(t *testing.T) {
	if !gatewayRouting {
		t.Skip("namespaces are host-wide when the gateway is not routed by uid")
	}
	connA := &testControlConn{identity: "1000"}
	connA2 := &testControlConn{identity: "1000"}
	connB := &testControlConn{identity: "1001"}
	unknown := &testControlConn{identity: "1000"}
	g := &guardServer{
		cfg:      Config{StateDir: testStateDir(t), LoopbackCIDR: "127.100.0.0/16"},
		reserved: reservations{Names: map[string]string{}},
		leases: map[string]*guardedLease{
			"gateway-a":  covGuardNetGatewayLease(connA, "1000"),
			"gateway-a2": covGuardNetGatewayLease(connA2, "1000"),
			"gateway-b":  covGuardNetGatewayLease(connB, "1001"),
		},
		aliases:     map[controlConn]map[string]string{},
		names:       map[controlConn]map[string]string{},
		connections: map[controlConn]string{connA: "1000", connA2: "1000", connB: "1001"},
	}
	for _, tc := range []struct {
		conn controlConn
		uid  string
		want bool
	}{
		{connA, "1000", true},
		{connA, "1001", false},
		{connA2, "1000", true},
		{connB, "1000", false},
		{connB, "1001", true},
		{unknown, "1000", false}, // not a served connection: no namespace
	} {
		if got := g.sameNamespace(tc.conn, tc.uid); got != tc.want {
			t.Errorf("sameNamespace(conn uid recorded for %v, %q) = %v, want %v", tc.conn, tc.uid, got, tc.want)
		}
	}

	alias := "3000.laptop." + testBrowserDomain
	aliases := map[string]string{alias: splitdns.BrowserGatewayHostname}
	if err := g.replaceAliases(t.Context(), connA, "1000", aliases); err != nil {
		t.Fatalf("A recording its alias: %v", err)
	}
	if g.aliases[connA][alias] != splitdns.BrowserGatewayHostname {
		t.Fatalf("A's alias not recorded: %v", g.aliases[connA])
	}

	// B is another OS user: A's alias occupies B's namespace not at all.
	if err := g.replaceAliases(t.Context(), connB, "1001", aliases); err != nil {
		t.Fatalf("B refused an alias A holds in a different namespace: %v", err)
	}
	if g.aliases[connB][alias] != splitdns.BrowserGatewayHostname {
		t.Fatalf("B's alias not recorded: %v", g.aliases[connB])
	}
	if g.reserved.Names[nameKey("1000", alias)] != "1000" || g.reserved.Names[nameKey("1001", alias)] != "1001" {
		t.Fatalf("reservations = %v, want one per OS user", g.reserved.Names)
	}

	// A2 is A's second connection: same namespace, so A's (and only A's) alias
	// blocks it, and the refusal records nothing for A2.
	err := g.replaceAliases(t.Context(), connA2, "1000", aliases)
	if err == nil || !strings.Contains(err.Error(), "browser alias belongs to another connection") {
		t.Fatalf("A2 overlapping A's alias error = %v, want refusal as another connection", err)
	}
	if _, held := g.aliases[connA2][alias]; held {
		t.Fatalf("A2's refused alias was recorded: %v", g.aliases[connA2])
	}
}
