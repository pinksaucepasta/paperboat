package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A game server that speaks TCP and UDP is one tunnel: one address, one port number, both made or neither.
func TestTCPAndUDPTunnelOnPostgres(t *testing.T) {
	f := newTRK07PostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_trk07_primary_"+f.suffix
	t.Cleanup(grantProPlan(t, f.database, account))
	label := "game-" + strings.ReplaceAll(strings.ToLower(f.suffix), "_", "-")
	create := func(id, label, udp string) error {
		key := id + "_" + f.suffix
		_, err := f.repository.Create(ctx, CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: testutil.EndpointID(key), StableEndpoint: "https://" + label + ".tunnels.example.test", ChosenAddress: true,
			AccountID: account, Name: strings.ReplaceAll(key, "_", "-"), AccessMode: AccessPublic, Origin: OriginRequest{Scheme: "tcp", Address: "127.0.0.1:25565"}, UDPOrigin: &OriginRequest{Scheme: "udp", Address: udp},
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host", HostID: host,
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: host, AuditEventID: "aud_" + key,
			NewID: func(prefix string) (string, error) { return prefix + "_" + key, nil }, PublicTCPPortMin: 28100, PublicTCPPortMax: 28160})
		return err
	}
	if err := create("tun_game", label, "127.0.0.1:25565"); err != nil {
		t.Fatal(err)
	}
	game := "tun_game_" + f.suffix
	var routes, ports, number int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*),count(DISTINCT public_tcp_port),min(public_tcp_port) FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, game).Scan(&routes, &ports, &number); err != nil || routes != 2 || ports != 1 {
		t.Fatalf("%d routes on %d port numbers, %v", routes, ports, err)
	}
	row, err := f.repository.Get(ctx, account, game)
	if want := fmt.Sprintf("%s.tunnels.example.test:%d", label, number); err != nil || row.StableEndpoint != want {
		t.Fatalf("address = %q, want %q (%v)", row.StableEndpoint, want, err)
	}
	if facts, err := f.repository.ViewFacts(ctx, []string{account}, []string{game}); err != nil || !slices.Equal(facts.Targets[game].Protocols, []string{"tcp", "udp"}) {
		t.Fatalf("protocols = %v, %v", facts.Targets[game].Protocols, err)
	}
	// A name on a domain of the owner's is for websites: a port's is refused with the address that works.
	base := "game-" + strings.ToLower(strings.ReplaceAll(f.suffix, "_", "-")) + ".example.net"
	testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), account, "", base)
	var web string
	if err := f.database.SQL().QueryRowContext(ctx, `INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_web_'||$2,$1,'web','http','managed',$3,'http','127.0.0.1:9000',false,'t','t') RETURNING id`, game, f.suffix, label+".tunnels.example.test").Scan(&web); err != nil {
		t.Fatal(err)
	}
	name := func(route, key string) error {
		_, err := f.repository.CreateResourceDomain(ctx, DomainRecord{OperationID: "op_" + key + f.suffix, AuditEventID: "aud_" + key + f.suffix, AccountID: account, TunnelID: game, DomainID: "dom_" + key + f.suffix, RouteID: route, Hostname: "play." + base, MatchType: "exact", ChallengeReference: "dns-challenge://" + key, DNSTarget: "target.example.test", IdempotencyKey: key + f.suffix, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: host, ActorType: "host", RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: host, Now: f.now})
		return err
	}
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnels SET entry_region='raw-one' WHERE id=$1`, game); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []string{"tcp", "udp"} {
		var port string
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=$1 AND protocol=$2`, game, protocol).Scan(&port); err != nil {
			t.Fatal(err)
		}
		if err := name(port, "name_"+protocol); !errors.Is(err, ErrPortHostname) || !strings.Contains(err.Error(), fmt.Sprintf("raw-one.tunnels.example.test:%d.", number)) {
			t.Errorf("a name for a %s port: %v", protocol, err)
		}
	}
	if err := name(web, "name_web"); err != nil {
		t.Errorf("a name for the website of the same tunnel: %v", err)
	}
	if err := create("tun_taken", label, "127.0.0.1:25565"); !errors.Is(err, ErrSubdomainTaken) {
		t.Errorf("a name in use: %v", err)
	}
	// The UDP half is refused (a service often abused, not confirmed): no TCP half stays.
	if err := create("tun_half", label+"-2", "127.0.0.1:53"); !errors.Is(err, ErrAbusedService) {
		t.Errorf("an abused UDP service: %v", err)
	}
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.tunnels WHERE id=$1`, "tun_half_"+f.suffix).Scan(&routes); err != nil || routes != 0 {
		t.Errorf("%d tunnels left half made, %v", routes, err)
	}
	if check, err := f.repository.CheckNewAddress(ctx, account, label+".tunnels.example.test"); err != nil || check.Free {
		t.Errorf("a name in use is free: %+v, %v", check, err)
	}
	if check, err := f.repository.CheckNewAddress(ctx, account, label+"-2.tunnels.example.test"); err != nil || !check.Free {
		t.Errorf("a free name is taken: %+v, %v", check, err)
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
		facts, err := f.repository.ViewFacts(ctx, []string{account}, []string{tunnel})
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
