package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A TCP and a UDP tunnel are reached at a name on their owner's domain, with the port they keep for life. The name may be a
// web tunnel's too, in the same workspace; nobody else gets it.
func TestPortTunnelOnOwnDomainOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	owner, ownerHost := f.accounts[0], "mch_trk07_primary_"+f.suffix
	other, otherHost := f.addAccount(t, "domains")
	hosts := map[string]string{owner: ownerHost, other: otherHost}
	base := "ports-" + strings.ReplaceAll(f.suffix, "_", "-") + ".example.test"
	name := "db." + base
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), owner, "", base)
	// Another account proved it owns the name below: its own domain, so only the binding's own rule keeps them apart.
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), other, "", name)

	n := 0
	id := func(kind string) string { n++; return fmt.Sprintf("%s_ownport_%d_%s", kind, n, f.suffix) }
	tunnel := func(account, scheme string) string {
		t.Helper()
		key := id("tun")
		endpoint := testutil.EndpointID(key)
		record := CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: endpoint, StableEndpoint: "https://" + testutil.EndpointLabel(endpoint) + ".tunnels.example.test",
			AccountID: account, Name: strings.ReplaceAll(key, "_", "-"), AccessMode: AccessPublic, Origin: OriginRequest{Scheme: scheme, Address: "127.0.0.1:5432"},
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: hosts[account], ActorType: "host", HostID: hosts[account],
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: hosts[account], AuditEventID: "aud_" + key,
			NewID: func(prefix string) (string, error) { return id(prefix), nil }, PublicTCPPortMin: 28100, PublicTCPPortMax: 28160}
		if _, err := f.repository.Create(ctx, record); err != nil {
			t.Fatalf("%s tunnel: %v", scheme, err)
		}
		return key
	}
	for _, account := range []string{owner, other} {
		t.Cleanup(grantProPlan(t, f.database, account))
	}
	port := func(tunnel string) (number int) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT coalesce(public_tcp_port,0) FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel).Scan(&number); err != nil {
			t.Fatal(err)
		}
		return number
	}
	bind := func(account, tunnel, strategy string) error {
		var route string
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel).Scan(&route); err != nil {
			t.Fatal(err)
		}
		key := id("dom")
		_, err := f.repository.CreateResourceDomain(ctx, DomainRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: account, TunnelID: tunnel, DomainID: key, RouteID: route,
			Hostname: name, MatchType: "exact", CertificateStrategy: strategy, ChallengeReference: "dns-challenge://" + key, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)),
			ActorID: account, AuditActorID: hosts[account], ActorType: "host", RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: hosts[account], Now: f.now})
		return err
	}
	endpoint := func(account, tunnel string) string {
		t.Helper()
		row, err := f.repository.Get(ctx, account, tunnel)
		if err != nil {
			t.Fatal(err)
		}
		return row.StableEndpoint
	}

	web, tcp, udp := tunnel(owner, "http"), tunnel(owner, "tcp"), tunnel(owner, "udp")
	number := port(tcp)
	if got := endpoint(owner, tcp); !strings.HasSuffix(got, fmt.Sprintf(".tunnels.example.test:%d", number)) {
		t.Fatalf("a TCP tunnel's own address = %q", got)
	}
	for _, each := range []struct{ tunnel, strategy string }{{web, "managed"}, {tcp, "none"}, {udp, "none"}} {
		if err := bind(owner, each.tunnel, each.strategy); err != nil {
			t.Fatalf("%s at %s: %v", each.tunnel, name, err)
		}
	}
	for tunnel, want := range map[string]string{tcp: fmt.Sprintf("%s:%d", name, number), udp: fmt.Sprintf("%s:%d", name, port(udp))} {
		if got := endpoint(owner, tunnel); got != want {
			t.Fatalf("address = %q, want %q", got, want)
		}
	}
	for what, err := range map[string]error{
		"the same tunnel twice":        bind(owner, tcp, "none"),
		"a second web tunnel":          bind(owner, tunnel(owner, "http"), "managed"),
		"another account's TCP tunnel": bind(other, tunnel(other, "tcp"), "none"),
		"another account's web tunnel": bind(other, tunnel(other, "http"), "managed"),
	} {
		if !errors.Is(err, ErrDomainConflict) {
			t.Errorf("%s at a name in use: %v", what, err)
		}
	}
	// Past every check in Go, PostgreSQL refuses the other account by itself.
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,
 certificate_strategy,certificate_state,workspace_domain_id,port_only) SELECT $1,$2,r.tunnel_id,r.id,$3,'exact',$1,$3,'none','not_applicable',wd.id,true
 FROM paperboat.tunnel_routes r, paperboat.workspace_domains wd WHERE r.tunnel_id=$4 AND wd.hostname=$3`, id("dom"), other, name, tunnel(other, "tcp")); !errors.Is(translate(err), ErrDomainConflict) {
		t.Errorf("another account's row: %v", err)
	}

	// Paused and resumed, the port is the same.
	for _, state := range []string{DesiredPaused, DesiredActive} {
		row, err := f.repository.Get(ctx, owner, tcp)
		if err != nil {
			t.Fatal(err)
		}
		key := id("op")
		if _, err := f.repository.Transition(ctx, StateRecord{OperationID: key, AuditEventID: "aud_" + key, AccountID: owner, TunnelID: tcp, DesiredState: state, ExpectedGeneration: row.Generation,
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: owner, AuditActorID: ownerHost, ActorType: "host", RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: ownerHost}); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		if got := endpoint(owner, tcp); got != fmt.Sprintf("%s:%d", name, number) {
			t.Fatalf("%s: address = %q, want port %d", state, got, number)
		}
	}
	// A lapsed domain is not shown: the address falls back to the tunnel's own.
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.workspace_domains SET ownership_state='failed' WHERE hostname=$1`, base); err != nil {
		t.Fatal(err)
	}
	if got := endpoint(owner, tcp); !strings.HasSuffix(got, fmt.Sprintf(".tunnels.example.test:%d", number)) {
		t.Fatalf("address on a lapsed domain = %q", got)
	}
}

// How many people a tunnel's list lets in is part of its view: none says only its owner, absent says no list limits it.
func TestViewCountsAllowedViewersOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account := f.accounts[0]
	tunnel := "tun_viewers_" + f.suffix
	f.createTunnel(t, account, "mch_trk07_primary_"+f.suffix, tunnel, "viewers")
	count := func() (int, bool) {
		t.Helper()
		facts, err := f.repository.ViewFacts(ctx, account, []string{tunnel})
		if err != nil {
			t.Fatal(err)
		}
		n, ok := facts.AllowedViewers[tunnel]
		return n, ok
	}
	if n, ok := count(); ok {
		t.Fatalf("no list, %d viewers", n)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,route_id,owner_account_id,audience,allowed_emails,updated_by_account)
 SELECT 'tunnel',tunnel_id,id,$2,'specific_emails',ARRAY['a@example.test','*@example.test'],$2 FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel, account); err != nil {
		t.Fatal(err)
	}
	if n, ok := count(); !ok || n != 2 {
		t.Fatalf("a list of two = %d %v", n, ok)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.browser_viewer_policies SET audience='owner',allowed_emails='{}' WHERE resource_id=$1`, tunnel); err != nil {
		t.Fatal(err)
	}
	if n, ok := count(); !ok || n != 0 {
		t.Fatalf("only its owner = %d %v", n, ok)
	}
}
