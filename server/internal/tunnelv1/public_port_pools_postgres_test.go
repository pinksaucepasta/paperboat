package tunnelv1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// portPools is three workspaces with one tunnel each: a and b can run their own edges, owner has a team server that a's
// personal workspace may use too.
type portPools struct {
	*trk07PostgresFixture
	t             *testing.T
	a, b, team    string
	teamServer    string
	ta, tb, tteam string
	n             int
}

func newPortPools(t *testing.T) *portPools {
	f := newTRK07PostgresFixture(t)
	p := &portPools{trk07PostgresFixture: f, t: t, a: f.accounts[0], team: "team-ports-" + f.suffix, teamServer: "shi_ports_" + f.suffix,
		ta: "tun_pool_a_" + f.suffix, tb: "tun_pool_b_" + f.suffix, tteam: "tun_pool_t_" + f.suffix}
	hostA := "mch_trk07_primary_" + f.suffix
	b, hostB := f.addAccount(t, "b")
	owner, hostOwner := f.addAccount(t, "owner")
	p.b = b
	node := "shn_ports_" + f.suffix
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id LIKE 'tun_pool_%'||$1`, `DELETE FROM paperboat.tunnels WHERE id LIKE 'tun_pool_%'||$1`, `DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id LIKE 'tun_pool_%'||$1`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id LIKE '%'||$1`, `DELETE FROM paperboat.selfhost_installations WHERE id='shi_ports_'||$1`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id='shn_ports_'||$1`, `DELETE FROM paperboat.teams WHERE team_id='team-ports-'||$1`} {
			if _, err := f.database.SQL().ExecContext(context.Background(), q, f.suffix); err != nil {
				t.Errorf("cleanup: %v: %s", err, q)
			}
		}
	})
	p.must(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, p.team, owner)
	p.must(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch) VALUES($1,'test','1.0','')`, node)
	p.must(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$2,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($2),2),'hex'),'\x00','ports','tunnel','team',$3,$1,true)`, p.teamServer, node, p.team)
	for _, row := range [][4]string{{p.ta, p.a, hostA, ""}, {p.tb, b, hostB, ""}, {p.tteam, owner, hostOwner, p.team}} {
		p.must(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id)
 VALUES($1,$2,$1,'endpoint_'||gen_random_uuid()::text,'https://'||md5($1)||'.example.test',$3,$2,'paused',NULLIF($4,''))`, row[0], row[1], row[2], row[3])
	}
	return p
}

func (p *portPools) exec(q string, args ...any) error {
	_, err := p.database.SQL().ExecContext(context.Background(), q, args...)
	return err
}

func (p *portPools) must(q string, args ...any) {
	p.t.Helper()
	if err := p.exec(q, args...); err != nil {
		p.t.Fatalf("%v: %s", err, q)
	}
}

// edges sets a workspace's edge policy as selfhost does: its own servers plus the named installations, or Paperboat's.
func (p *portPools) edges(kind, id, mode string, servers ...string) error {
	return p.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES($1,$2,'tunnel',$3,string_to_array($4,','))
 ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode,installation_ids=excluded.installation_ids`, kind, id, mode, strings.Join(servers, ","))
}

// route gives tunnel a public TCP route on exactly port.
func (p *portPools) route(id, tunnel string, port int) error {
	return p.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,
 preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port) VALUES($1,$2,$1,'tcp','managed','pool.example.test','tcp','127.0.0.1:9000',false,'t','t','listener_'||$1,$3)`, id, tunnel, port)
}

func (p *portPools) add(tunnel string, port int) error {
	p.n++
	return p.route(fmt.Sprintf("rte_pool_%d_%s", p.n, p.suffix), tunnel, port)
}

func (p *portPools) pools(tunnel string, port int) (pools string) {
	p.t.Helper()
	if err := p.database.SQL().QueryRowContext(context.Background(), `SELECT coalesce(string_agg(pool,',' ORDER BY pool),'') FROM paperboat.tunnel_public_ports WHERE tunnel_id=$1 AND port=$2 AND released_at IS NULL`, tunnel, port).Scan(&pools); err != nil {
		p.t.Fatal(err)
	}
	return pools
}

// drop deletes a tunnel's routes and lets the day pass in which its numbers stay with their last owner.
func (p *portPools) drop(tunnel string) {
	p.t.Helper()
	p.must(`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
	p.must(`UPDATE paperboat.tunnel_public_ports SET released_at=now()-interval '25 hours' WHERE tunnel_id=$1`, tunnel)
}

func portRefused(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.ConstraintName == "tunnel_public_ports_owner"
}

func TestPublicPortPoolsOnPostgres(t *testing.T) {
	p := newPortPools(t)
	ok := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const port = 28011
	ok("a on its own edges", p.edges("account", p.a, "self-hosted-only"))
	ok("a's number", p.add(p.ta, port))
	ok("the same number on Paperboat's edges", p.add(p.tb, port))
	ok("the same number on a team's own edges", errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer), p.add(p.tteam, port)))
	if a, b, team := p.pools(p.ta, port), p.pools(p.tb, port), p.pools(p.tteam, port); a != "account:"+p.a || b != "paperboat-1" || team != "team:"+p.team {
		t.Fatalf("pools: a %q, b %q, team %q", a, b, team)
	}

	// The number is taken where a tunnel would move: the change is refused, says why and changes nothing.
	for what, err := range map[string]error{"to Paperboat's edges": p.edges("account", p.a, "managed-only"), "onto the team's server": p.edges("account", p.a, "self-hosted-only", p.teamServer)} {
		if !portRefused(err) || !strings.Contains(err.Error(), fmt.Sprintf("Public port %d of tunnel %q", port, p.ta)) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if got := p.pools(p.ta, port); got != "account:"+p.a {
		t.Fatalf("a refused change moved the claim: %q", got)
	}

	// A member's personal workspace on the team's server and the team never share a number.
	p.drop(p.tteam)
	ok("onto the team's server once the number is free there", p.edges("account", p.a, "self-hosted-only", p.teamServer))
	if err := p.add(p.tteam, port); !portRefused(err) {
		t.Fatalf("the team took a member's number on its own server: %v", err)
	}
	// Leaving that server keeps the number there for a day: the old edge may still be finishing with the tunnel.
	ok("off the team's server", p.edges("account", p.a, "self-hosted-only"))
	if err := p.add(p.tteam, port); !portRefused(err) {
		t.Fatalf("a number was given away while its tunnel may still be served there: %v", err)
	}

	// Back to Paperboat's edges: the number moves whole, and the own pools let go of it (held for its owner).
	p.drop(p.tb)
	ok("to Paperboat's edges once the number is free there", p.edges("account", p.a, "managed-only"))
	if got := p.pools(p.ta, port); got != "paperboat-1" {
		t.Fatalf("pools after the change: %q", got)
	}
	if err := p.add(p.tb, port); !portRefused(err) {
		t.Fatalf("two tunnels on Paperboat's edges share a number: %v", err)
	}

	// The allocator avoids numbers held in any pool, and shares one between pools only when nothing else is left.
	free := func(tunnel string, high int) (n *int) {
		t.Helper()
		if err := p.database.SQL().QueryRowContext(context.Background(), `SELECT paperboat.free_public_port_v1($1,$2,$3)`, tunnel, port, high).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := free(p.tteam, port+1); n == nil || *n != port+1 {
		t.Fatalf("with a number nobody holds: %v", n)
	}
	if n := free(p.tb, port); n != nil {
		t.Fatalf("Paperboat's pool gave out a held number: %d", *n)
	}
	ok("the team's servers", p.edges("team", p.team, "self-hosted-only"))
	if n := free(p.tteam, port); n != nil {
		t.Fatalf("a number its last owner still holds on the team's server was offered: %d", *n)
	}
	p.must(`UPDATE paperboat.tunnel_public_ports SET released_at=now()-interval '25 hours' WHERE tunnel_id=$1 AND released_at IS NOT NULL`, p.ta)
	if n := free(p.tteam, port); n == nil || *n != port {
		t.Fatalf("another pool's number is the only one left: %v", n)
	}

	// A second pool of Paperboat's: the same number again, and the tunnel is still in that pool after its own edges and back.
	p.must(`UPDATE paperboat.tunnels SET public_port_pool='paperboat-2' WHERE id=$1`, p.tb)
	if n := free(p.tb, port); n == nil || *n != port {
		t.Fatalf("the second pool's number: %v", n)
	}
	ok("the number in the second pool", p.add(p.tb, port))
	ok("to own edges and back", errors.Join(p.edges("account", p.b, "self-hosted-only"), p.edges("account", p.b, "managed-only")))
	if a, b := p.pools(p.ta, port), p.pools(p.tb, port); a != "paperboat-1" || b != "paperboat-2" {
		t.Fatalf("two of Paperboat's pools: a %q, b %q", a, b)
	}
}

// One number, one tunnel within a pool, also when both are claimed at the same moment by two workspaces that meet on one
// server, and also when a workspace changes its edges while the other claims.
func TestPublicPortPoolRacesOnPostgres(t *testing.T) {
	p := newPortPools(t)
	if err := errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer), p.edges("account", p.a, "self-hosted-only", p.teamServer)); err != nil {
		t.Fatal(err)
	}
	both := func(one, two func() error) (error, error) {
		start, done := make(chan struct{}), make(chan error, 1)
		go func() { <-start; done <- one() }()
		close(start)
		second := two()
		return <-done, second
	}
	for round := range 30 {
		first, second := both(func() error { return p.route(fmt.Sprintf("rte_pool_ra%d_%s", round, p.suffix), p.ta, 28100+round) },
			func() error { return p.route(fmt.Sprintf("rte_pool_rt%d_%s", round, p.suffix), p.tteam, 28100+round) })
		if (first == nil) == (second == nil) || !portRefused(errors.Join(first, second)) {
			t.Fatalf("round %d: want exactly one winner: %v / %v", round, first, second)
		}
	}
	for round := range 30 {
		p.drop(p.ta)
		p.drop(p.tb)
		p.drop(p.tteam)
		if err := errors.Join(p.edges("account", p.a, "self-hosted-only"), p.add(p.tb, 28200)); err != nil {
			t.Fatal(err)
		}
		claim, move := both(func() error { return p.route(fmt.Sprintf("rte_pool_rm%d_%s", round, p.suffix), p.ta, 28200) },
			func() error { return p.edges("account", p.a, "managed-only") })
		if (claim == nil) == (move == nil) || !portRefused(errors.Join(claim, move)) {
			t.Fatalf("round %d: a claim and a move onto the same number: %v / %v", round, claim, move)
		}
	}
}
