package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A game server that speaks TCP and UDP is one tunnel: one address, one port number, both made or neither.
func TestTCPAndUDPTunnelOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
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
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account := f.accounts[0]
	tunnel := "tun_viewers_" + f.suffix
	f.createTunnel(t, account, "mch_tunnel_primary_"+f.suffix, tunnel, "viewers")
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
	// The answer to a delete still says what the tunnel led to: pb takes an ended one without it for a broken answer.
	ended := "tun_ended_" + f.suffix
	f.createTunnel(t, account, "mch_tunnel_primary_"+f.suffix, ended, "ended")
	for _, change := range []string{`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE tunnel_id=$1`, `UPDATE paperboat.tunnels SET desired_state='deleted',deleted_at=now() WHERE id=$1`} {
		if _, err := f.database.SQL().ExecContext(ctx, change, ended); err != nil {
			t.Fatal(err)
		}
	}
	if facts, err := f.repository.ViewFacts(ctx, []string{account}, []string{ended}); err != nil || facts.Targets[ended].Target.Address == "" {
		t.Fatalf("a deleted tunnel's target: %+v, %v", facts.Targets[ended], err)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,updated_by_account)
 VALUES('tunnel',$1,$2,'specific_emails',ARRAY['a@example.test','*@example.test'],$2)`, tunnel, account); err != nil {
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

// A tunnel that serves no website any more says so: only it has a list of people.
func TestViewProtocolsAreTheActiveRoutesOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account, tunnel := f.accounts[0], "tun_protocols_"+f.suffix
	f.createTunnel(t, account, "mch_tunnel_primary_"+f.suffix, tunnel, "protocols")
	for state, want := range map[string][]string{"active": {"http"}, "disabled": nil} {
		if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_routes SET desired_state=$2 WHERE tunnel_id=$1`, tunnel, state); err != nil {
			t.Fatal(err)
		}
		if facts, err := f.repository.ViewFacts(ctx, []string{account}, []string{tunnel}); err != nil || !slices.Equal(facts.Targets[tunnel].Protocols, want) {
			t.Errorf("%s: protocols = %v, %v", state, facts.Targets[tunnel].Protocols, err)
		}
	}
}

// A change of who can open a tunnel waits for the one before it and is then refused by its version: it never ends a list,
// or records that it did, on a version it did not read.
func TestStaleAccessChangeLeavesTheListOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	manager, _ := f.addAccount(t, "manager")
	tunnel := "tun_stale_" + f.suffix
	t.Cleanup(func() { // it names the manager, whose account goes before the owner's
		_, _ = f.database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, tunnel)
	})
	f.createTunnel(t, account, host, tunnel, "stale")
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnels SET access_mode='private' WHERE id=$1`, tunnel); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,allowed_emails,generation,updated_by_account)
 VALUES('tunnel',$1,$2,'specific_emails','{guest@partner.test}',4,$2)`, tunnel, account); err != nil {
		t.Fatal(err)
	}
	var generation int64
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	patch := func(key string, generation int64) error {
		mode := AccessPrivate
		_, err := f.repository.Patch(ctx, PatchRecord{OperationID: "op_" + key + f.suffix, AuditEventID: "aud_" + key + f.suffix, TunnelID: tunnel, AccountID: account, AccessMode: &mode,
			ExpectedGeneration: generation, IdempotencyKey: key + f.suffix, RequestHash: sha256.Sum256([]byte(key)), ActorID: manager, AuditActorID: manager, ActorType: "user",
			RequestID: "req_" + key + f.suffix, CorrelationID: "corr_" + key + f.suffix, Now: f.now})
		return err
	}
	state := func() (got string) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT audience||' '||generation||' '||updated_by_account||' '||(SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='tunnel.access_changed')
 FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, tunnel).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	first, err := f.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback() }()
	var holder int
	if err := first.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if _, err := first.ExecContext(ctx, `UPDATE paperboat.tunnels SET generation=generation+1 WHERE id=$1`, tunnel); err != nil {
		t.Fatal(err)
	}
	stale := make(chan error, 1)
	go func() { stale <- patch("stale", generation) }()
	for waiting := false; !waiting; {
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-stale:
			t.Fatalf("the change did not wait for the one before it: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-stale; !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("a stale change = %v, want ErrGenerationConflict", err)
	}
	if got, want := state(), "specific_emails 4 "+account+" 0"; got != want {
		t.Fatalf("after a stale change: %q, want %q", got, want)
	}
	// The change that holds is recorded as its maker's, not as the owner's.
	if err := patch("current", generation+1); err != nil {
		t.Fatal(err)
	}
	if got, want := state(), "owner 5 "+manager+" 1"; got != want {
		t.Fatalf("after the change: %q, want %q", got, want)
	}
}
