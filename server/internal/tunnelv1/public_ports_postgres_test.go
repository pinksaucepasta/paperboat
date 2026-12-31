package tunnelv1

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A public port number has one owner for TCP and UDP: the second protocol gets the same number, nobody else ever gets
// the free half, and the number is free again only a day after both are gone.
func TestPublicPortHasOneOwnerForBothProtocolsOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	other, otherHost := f.addAccount(t, "other")
	owner, ownerHost := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	const port = 26011
	tunnels := map[string]string{owner: "tun_ports_a_" + f.suffix, other: "tun_ports_b_" + f.suffix}
	hosts := map[string]string{owner: ownerHost, other: otherHost}
	for account, tunnel := range tunnels {
		t.Cleanup(grantProPlan(t, f.database, account))
		f.createTunnel(t, account, hosts[account], tunnel, "ports-"+account)
	}
	n := 0
	add := func(account, protocol, address string, low int32) (ResourceMutationRecord, error) {
		n++
		r := tunnelRouteInput(f, account, hosts[account], tunnels[account], fmt.Sprintf("rte_ports_%d_%s", n, f.suffix), fmt.Sprintf("%s-%d", protocol, n), "ports.example.test")
		r.Protocol, r.MatchType, r.PathPrefix, r.Origin = protocol, "managed", sql.NullString{}, RouteOriginRequest{Scheme: protocol, Address: address}
		r.PublicTCPListenerID, r.PublicTCPPortMin, r.PublicTCPPortMax = fmt.Sprintf("listener_ports_%d_%s", n, f.suffix), low, low
		return f.repository.CreateResourceRoute(ctx, r)
	}
	mustAdd := func(account, protocol string, low int32) ResourceMutationRecord {
		t.Helper()
		result, err := add(account, protocol, "127.0.0.1:19132", low)
		if err != nil {
			t.Fatalf("%s route: %v", protocol, err)
		}
		if result.Route.PublicTcpPort.Int32 != port {
			t.Fatalf("%s route got port %d, want %d", protocol, result.Route.PublicTcpPort.Int32, port)
		}
		return result
	}
	refused := func(when, protocol string) {
		t.Helper()
		if _, err := add(other, protocol, "127.0.0.1:19132", port); !errors.Is(err, ErrPublicListenerCapacity) {
			t.Fatalf("%s: another account's %s route on the number: %v", when, protocol, err)
		}
	}
	remove := func(route ResourceMutationRecord) {
		t.Helper()
		n++
		key := fmt.Sprintf("delete-ports-%d-%s", n, f.suffix)
		if _, err := f.repository.DeleteResourceRoute(ctx, RouteRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: owner, TunnelID: tunnels[owner],
			RouteID: route.Route.ID, ExpectedGeneration: route.Route.Generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: owner, AuditActorID: owner,
			ActorType: "user", RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: ownerHost, Now: f.now}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := add(owner, "udp", "127.0.0.1:11211", port); !errors.Is(err, ErrAbusedService) || !strings.Contains(err.Error(), "Local port 11211 on your machine is usually Memcached") {
		t.Fatalf("publishing Memcached without a confirmation: %v", err)
	}
	tcp := mustAdd(owner, "tcp", port)
	refused("only TCP in use", "udp")
	udp := mustAdd(owner, "udp", port+1) // the range offers another number; the tunnel's own wins
	if udp.Route.IdleTimeoutMs != 90000 || udp.Route.ProxyProtocol != "off" {
		t.Fatalf("udp route = %+v", udp.Route)
	}
	remove(tcp)
	refused("only UDP left", "tcp")
	tcp = mustAdd(owner, "tcp", port+1)
	remove(udp)
	remove(tcp)
	refused("released a moment ago", "udp")
	tcp = mustAdd(owner, "tcp", port) // its last owner takes it back at once
	remove(tcp)
	if _, err := f.database.SQL().ExecContext(ctx, `UPDATE paperboat.tunnel_public_ports SET released_at=now()-interval '25 hours' WHERE tunnel_id=$1`, tunnels[owner]); err != nil {
		t.Fatal(err)
	}
	if result, err := add(other, "udp", "127.0.0.1:19132", port); err != nil || result.Route.PublicTcpPort.Int32 != port {
		t.Fatalf("the number is not free a day after both routes are gone: %v", err)
	}
}

// Two accounts that insert the two halves of one number at the same moment, past every check in Go: PostgreSQL lets
// exactly one win, every time.
func TestPublicPortRaceOfTwoAccountsOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	other, otherHost := f.addAccount(t, "racer")
	tunnels := []string{"tun_race_a_" + f.suffix, "tun_race_b_" + f.suffix}
	f.createTunnel(t, f.accounts[0], "mch_tunnel_primary_"+f.suffix, tunnels[0], "race-a-"+f.suffix)
	f.createTunnel(t, other, otherHost, tunnels[1], "race-b-"+f.suffix)
	insert := func(round, side int) error {
		_, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,
 preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port) VALUES($1,$2,$1,$3,'managed','race.example.test',$3,'127.0.0.1:9000',false,'race','race',$4,$5)`,
			fmt.Sprintf("rte_race_%d_%d_%s", round, side, f.suffix), tunnels[side], []string{"tcp", "udp"}[(side+round)%2], fmt.Sprintf("listener_race_%d_%d_%s", round, side, f.suffix), 27000+round)
		return err
	}
	const rounds = 40
	results := make(chan [2]error, rounds)
	for round := range rounds {
		go func() {
			var errs [2]error
			start, done := make(chan struct{}), make(chan struct{}, 2)
			for side := range 2 {
				go func() { <-start; errs[side] = insert(round, side); done <- struct{}{} }()
			}
			close(start)
			<-done
			<-done
			results <- errs
		}()
	}
	for range rounds {
		errs := <-results
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Errorf("want exactly one winner: %v / %v", errs[0], errs[1])
			continue
		}
		var refused *pgconn.PgError
		if !errors.As(errors.Join(errs[0], errs[1]), &refused) || refused.ConstraintName != "tunnel_public_ports_owner" {
			t.Errorf("the loser's error: %v", errors.Join(errs[0], errs[1]))
		}
	}
	// Releasing one protocol while the same tunnel adds the other never loses the claim.
	if _, err := f.database.SQL().ExecContext(ctx, `DELETE FROM paperboat.tunnel_routes WHERE tunnel_id=ANY($1)`, tunnels); err != nil {
		t.Fatal(err)
	}
	var claims int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.tunnel_public_ports WHERE tunnel_id=ANY($1) AND released_at IS NULL`, tunnels).Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("%d ports still claimed after their routes are gone (%v)", claims, err)
	}
	if _, err := f.database.SQL().ExecContext(ctx, `DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id=ANY($1)`, tunnels); err != nil {
		t.Fatal(err)
	}
	for round := range rounds {
		if err := insert(round, 0); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 2*rounds)
	for round := range rounds {
		go func() {
			_, err := f.database.SQL().ExecContext(ctx, `DELETE FROM paperboat.tunnel_routes WHERE id=$1`, fmt.Sprintf("rte_race_%d_0_%s", round, f.suffix))
			done <- err
		}()
		go func() {
			_, err := f.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,
 preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port) VALUES($1,$2,$1,$3,'managed','race.example.test',$3,'127.0.0.1:9000',false,'race','race',$1,$4)`,
				fmt.Sprintf("rte_swap_%d_%s", round, f.suffix), tunnels[0], []string{"udp", "tcp"}[round%2], 27000+round)
			done <- err
		}()
	}
	for range 2 * rounds {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.tunnel_public_ports WHERE tunnel_id=$1 AND released_at IS NULL`, tunnels[0]).Scan(&claims); err != nil || claims != rounds {
		t.Fatalf("%d of %d ports are claimed after one protocol replaced the other (%v)", claims, rounds, err)
	}
}
