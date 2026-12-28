package tunnelv1

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// portPools is three workspaces with one tunnel each: a and b can run their own edges, owner has a team server (in its region
// own) that a's personal workspace may use too, and a one of their own in a region of the same name. Both have a domain for it. Paperboat serves in regions r1, both workspaces' primary one, and r2.
type portPools struct {
	*trk07PostgresFixture
	t             *testing.T
	a, b, team    string
	teamServer    string
	home          string // a's server
	owner         string // of the team
	r1, r2, own   string
	ta, tb, tteam string
	n             int
}

func newPortPools(t *testing.T) *portPools {
	f := newTRK07PostgresFixture(t)
	p := &portPools{trk07PostgresFixture: f, t: t, a: f.accounts[0], team: "team-ports-" + strings.ReplaceAll(f.suffix, "_", "-"), teamServer: "shi_ports_" + f.suffix, home: "shi_ports_home_" + f.suffix,
		r1: "ports-one-" + f.suffix, r2: "ports-two-" + f.suffix, own: "ports-own-" + f.suffix,
		ta: "tun_pool_a_" + f.suffix, tb: "tun_pool_b_" + f.suffix, tteam: "tun_pool_t_" + f.suffix}
	hostA := "mch_trk07_primary_" + f.suffix
	b, hostB := f.addAccount(t, "b")
	owner, hostOwner := f.addAccount(t, "owner")
	p.b, p.owner = b, owner
	node := "shn_ports_" + f.suffix
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id LIKE 'tun_pool_%'||$1`, `DELETE FROM paperboat.tunnels WHERE id LIKE 'tun_pool_%'||$1`, `DELETE FROM paperboat.tunnel_public_ports WHERE tunnel_id LIKE 'tun_pool_%'||$1`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id LIKE '%'||$1`, `DELETE FROM paperboat.selfhost_installations WHERE id LIKE 'shi_ports_%'||$1`, `DELETE FROM paperboat.workspace_edge_sets WHERE scope_id LIKE '%'||$1`, `DELETE FROM paperboat.selfhost_regions WHERE scope_id LIKE '%'||$1`,
			`DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE 'shn_ports_%'||$1`, `DELETE FROM paperboat.operator_regions WHERE id LIKE 'ports-%'||$1`, `DELETE FROM paperboat.teams WHERE team_id LIKE 'team-ports-'||$1`} {
			if _, err := f.database.SQL().ExecContext(context.Background(), q, f.suffix); err != nil {
				t.Errorf("cleanup: %v: %s", err, q)
			}
		}
	})
	p.must(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, p.team, owner)
	for _, region := range []string{p.r1, p.r2} {
		p.must(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, region)
		p.server("shi_"+region, "shn_ports_"+region, region, "global", "global")
	}
	p.server(p.teamServer, node, p.own, "team", p.team)
	p.server(p.home, "shn_ports_home_"+f.suffix, p.own, "account", p.a)
	testutil.OwnRegionDomain(t, f.database.SQL(), p.a, "", p.own)
	testutil.OwnRegionDomain(t, f.database.SQL(), owner, p.team, p.own)
	p.must(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, p.team, p.a)
	p.primary("account", p.a, "managed-only", p.r1)
	p.primary("account", b, "managed-only", p.r1)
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

// server is an edge that serves in region.
func (p *portPools) server(id, node, region, kind, scope string) {
	p.t.Helper()
	p.must(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now()+interval '10 minutes',$2,$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, node, region)
	p.must(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$2,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($2),2),'hex'),'\x00',$1,'tunnel',$3,$4,$1,true)`, id, node, kind, scope)
}

// primary stores the regions a workspace chose, the primary one first.
func (p *portPools) primary(kind, id, mode string, regions ...string) {
	p.t.Helper()
	p.must(`INSERT INTO paperboat.workspace_edge_sets(scope_kind,scope_id,mode,regions) VALUES($1,$2,$3,string_to_array($4,','))
 ON CONFLICT(scope_kind,scope_id) DO UPDATE SET mode=excluded.mode,regions=excluded.regions`, kind, id, mode, strings.Join(regions, ","))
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
	if err := p.database.SQL().QueryRowContext(context.Background(), `SELECT coalesce(string_agg(pool,',' ORDER BY pool COLLATE "C"),'') FROM paperboat.tunnel_public_ports WHERE tunnel_id=$1 AND port=$2 AND released_at IS NULL`, tunnel, port).Scan(&pools); err != nil {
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
	atHome := "account:" + p.a + ":" + p.own + ",node:" + p.home
	ok("a on its own edges", p.edges("account", p.a, "self-hosted-only", p.home))
	ok("a's number", p.add(p.ta, port))
	ok("the same number on Paperboat's edges", p.add(p.tb, port))
	ok("the same number on a team's own edges", errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer), p.add(p.tteam, port)))
	if a, b, team := p.pools(p.ta, port), p.pools(p.tb, port), p.pools(p.tteam, port); a != atHome || b != p.r1 || team != "node:"+p.teamServer+",team:"+p.team+":"+p.own {
		t.Fatalf("pools: a %q, b %q, team %q", a, b, team)
	}

	// The number is taken on another server of the same kind: the change is refused, says why and changes nothing.
	if err := p.edges("account", p.a, "self-hosted-only", p.home, p.teamServer); !portRefused(err) || !strings.Contains(err.Error(), fmt.Sprintf("Public port %d of tunnel %q", port, p.ta)) {
		t.Fatalf("onto the team's server: %v", err)
	}
	if got := p.pools(p.ta, port); got != atHome {
		t.Fatalf("a refused change moved the claim: %q", got)
	}

	// A member's personal workspace on the team's server and the team never share a number.
	p.drop(p.tteam)
	ok("onto the team's server once the number is free there", p.edges("account", p.a, "self-hosted-only", p.home, p.teamServer))
	if err := p.add(p.tteam, port); !portRefused(err) {
		t.Fatalf("the team took a member's number on its own server: %v", err)
	}
	// Leaving that server keeps the number there for a day: the old edge may still be finishing with the tunnel.
	ok("off the team's server", p.edges("account", p.a, "self-hosted-only", p.home))
	if err := p.add(p.tteam, port); !portRefused(err) {
		t.Fatalf("a number was given away while its tunnel may still be served there: %v", err)
	}

	// Back to Paperboat's edges: the number moves whole, and is free at once in the own pools.
	p.drop(p.tb)
	ok("to Paperboat's edges once the number is free there", p.edges("account", p.a, "managed-only"))
	if got := p.pools(p.ta, port); got != p.r1 {
		t.Fatalf("pools after the change: %q", got)
	}
	if err := p.add(p.tb, port); !portRefused(err) {
		t.Fatalf("two tunnels on Paperboat's edges share a number: %v", err)
	}

	// The allocator avoids numbers held in any pool, and shares one between pools only when nothing else is left.
	free := func(tunnel string, high int) (n *int) {
		t.Helper()
		if err := p.database.SQL().QueryRowContext(context.Background(), `SELECT paperboat.free_public_port_v1($1,$2,$3,'')`, tunnel, port, high).Scan(&n); err != nil {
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
	if n := free(p.tteam, port); n == nil || *n != port {
		t.Fatalf("a number is free at once where the tunnel moved away from: %v", n)
	}

	// Another of Paperboat's regions: the same number again, for a tunnel of a workspace whose primary region that is. A tunnel
	// keeps its region when the workspace chooses another.
	p.primary("account", p.b, "managed-only", p.r2)
	if n := free(p.tb, port); n != nil {
		t.Fatalf("a tunnel moved to the workspace's new primary region: %d", *n)
	}
	p.must(`UPDATE paperboat.tunnels SET entry_region=NULL WHERE id=$1`, p.tb)
	if n := free(p.tb, port); n == nil || *n != port {
		t.Fatalf("the second region's number: %v", n)
	}
	ok("the number in the second region", p.add(p.tb, port))
	var refused *pgconn.PgError
	if err := p.edges("account", p.b, "self-hosted-only"); !errors.As(err, &refused) || refused.ConstraintName != "tunnel_region_domain" {
		t.Fatalf("a public port on own edges without an edge: %v", err)
	}
	if a, b := p.pools(p.ta, port), p.pools(p.tb, port); a != p.r1 || b != p.r2 {
		t.Fatalf("two of Paperboat's regions: a %q, b %q", a, b)
	}
}

// One number, one tunnel within a pool, also when both are claimed at the same moment by two workspaces that meet on one
// server, and also when a workspace changes its edges while the other claims.
func TestPublicPortPoolRacesOnPostgres(t *testing.T) {
	p := newPortPools(t)
	// Since migration 1233 a personal workspace uses a team's server only when that server is explicitly shared with it.
	serverID := "srv_ports_race_" + p.suffix
	p.must(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'team',$2,'team-race','Team Race',$3,'192.0.2.1')`, serverID, p.team, p.own)
	p.must(`UPDATE paperboat.selfhost_installations SET server_id=$2 WHERE id=$1`, p.teamServer, serverID)
	p.must(`INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug) VALUES($1,'account',$2,$3,'team-race')`, serverID, p.a, p.own)
	t.Cleanup(func() {
		_, _ = p.database.SQL().ExecContext(context.Background(), `UPDATE paperboat.selfhost_installations SET server_id=NULL WHERE id=$1`, p.teamServer)
		_, _ = p.database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, serverID)
	})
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
		if err := errors.Join(p.edges("account", p.a, "self-hosted-only", p.home), p.add(p.tb, 28200)); err != nil {
			t.Fatal(err)
		}
		claim, move := both(func() error { return p.route(fmt.Sprintf("rte_pool_rm%d_%s", round, p.suffix), p.ta, 28200) },
			func() error { return p.edges("account", p.a, "managed-only") })
		// The move is never refused; the claim is when it comes after the move.
		if move != nil || claim != nil && !portRefused(claim) {
			t.Fatalf("round %d: a claim and a move onto the same number: %v / %v", round, claim, move)
		}
		var shared int
		if err := p.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM (SELECT 1 FROM paperboat.tunnel_routes WHERE tunnel_id IN ($1,$2) AND protocol='tcp' GROUP BY public_tcp_port HAVING count(DISTINCT tunnel_id)>1) x`, p.ta, p.tb).Scan(&shared); err != nil || shared != 0 {
			t.Fatalf("round %d: two tunnels share %d numbers: %v", round, shared, err)
		}
	}
}

// A tunnel comes in on its workspace's primary region or the one its creator named among the workspace's own, and keeps it.
func TestTunnelEntryRegionOnPostgres(t *testing.T) {
	p := newPortPools(t)
	choose := func(tunnel, region string) error {
		return p.database.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error { return chooseEntryRegionTx(ctx, tx, tunnel, region) })
	}
	entry := func(tunnel string) EntryRegion {
		t.Helper()
		regions, err := EntryRegions(t.Context(), p.database.Pool(), []string{tunnel})
		if err != nil {
			t.Fatal(err)
		}
		return regions[tunnel]
	}
	refused := func(err error, words string) {
		t.Helper()
		if !errors.Is(err, ErrRegionChoice) || !strings.Contains(err.Error(), words) {
			t.Fatalf("want a refusal with %q, got %v", words, err)
		}
	}
	// Paperboat's edges: the primary region, never a chosen one.
	refused(choose(p.ta, p.r2), "chosen automatically")
	if got := entry(p.ta); got != (EntryRegion{}) {
		t.Fatalf("a tunnel without public ports has a region: %+v", got)
	}
	if err := p.add(p.ta, 28301); err != nil {
		t.Fatal(err)
	}
	if got := entry(p.ta); got.Region != (tunnelshared.Region{ID: p.r1, Name: p.r1, Online: true}) || got.host != strings.ReplaceAll(p.r1, "_", "-")+".example.test" {
		t.Fatalf("the primary region: %+v", got)
	}

	// Own edges in two regions, the second one primary.
	second, secondServer := "ports-lab-"+p.suffix, "shi_ports_lab_"+p.suffix
	p.server(secondServer, "shn_ports_lab_"+p.suffix, second, "team", p.team)
	p.must(`INSERT INTO paperboat.selfhost_regions(scope_kind,scope_id,slug,display_name) VALUES('team',$1,$2,'Lab')`, p.team, second)
	p.primary("team", p.team, "self-hosted-only", second, p.own)
	if err := p.edges("team", p.team, "self-hosted-only", p.teamServer, secondServer); err != nil {
		t.Fatal(err)
	}
	labHost, garageHost := testutil.OwnRegionDomain(t, p.database.SQL(), p.owner, p.team, second), testutil.OwnRegionDomain(t, p.database.SQL(), p.owner, p.team, p.own)
	refused(choose(p.tteam, "Lab"), "chosen automatically") // the closest regions, which nobody picked
	p.must(`UPDATE paperboat.workspace_edge_sets SET chosen=true WHERE scope_kind='team' AND scope_id=$1`, p.team)
	refused(choose(p.tteam, "Nowhere"), "Choose one of: Lab, "+p.own)
	other := "tun_pool_t2_" + p.suffix
	p.must(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id)
 SELECT $1,account_id,$1,'endpoint_'||gen_random_uuid()::text,'https://'||md5($1)||'.example.test',created_by_host_id,created_by_actor_id,'paused',owner_team_id FROM paperboat.tunnels WHERE id=$2`, other, p.tteam)
	if err := errors.Join(choose(other, p.own), p.add(p.tteam, 28302), p.add(other, 28302)); err != nil {
		t.Fatalf("one number in two regions: %v", err)
	}
	var byDefault string
	if err := p.database.SQL().QueryRowContext(t.Context(), `SELECT id FROM paperboat.default_tunnel_region_v1('team',$1)`, p.team).Scan(&byDefault); err != nil || byDefault != second {
		t.Fatalf("the default region announced: %q, %v", byDefault, err)
	}
	lab, garage := entry(p.tteam), entry(other)
	if lab.Region != (tunnelshared.Region{ID: second, Name: "Lab", Online: true}) || garage.ID != p.own || lab.host != labHost || garage.host != garageHost {
		t.Fatalf("own regions: %+v and %+v", lab, garage)
	}
	if err := choose(p.tteam, "Lab"); err != nil {
		t.Fatalf("its own region named again: %v", err)
	}
	refused(choose(p.tteam, p.own), "ports are in Lab")

	// The region is down only while no edge of it serves; a second edge keeps it up.
	silent := func(node, heartbeat string) {
		p.must(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()+$2::interval WHERE id=$1`, node, heartbeat)
	}
	silent("shn_ports_lab_"+p.suffix, "-1 minute")
	if got := entry(p.tteam); got.Online || got.ID != second {
		t.Fatalf("no edge of the region serves: %+v", got)
	}
	p.server("shi_ports_lab2_"+p.suffix, "shn_ports_lab2_"+p.suffix, second, "team", p.team)
	if err := p.edges("team", p.team, "self-hosted-only", p.teamServer, secondServer, "shi_ports_lab2_"+p.suffix); err != nil {
		t.Fatal(err)
	}
	if got := entry(p.tteam); !got.Online || got.host != lab.host {
		t.Fatalf("the second edge of the region serves: %+v", got)
	}
}

// A tunnel gets the number its service listens on when its region has that free, and the same number in another region once DNS
// has the region's name; before that only a number nobody has.
func TestPublicPortPrefersTheServicesOwnOnPostgres(t *testing.T) {
	p := newPortPools(t)
	pick := func(tunnel, origin string) (port int) {
		t.Helper()
		if err := p.database.SQL().QueryRowContext(t.Context(), `SELECT paperboat.free_public_port_v1($1,10000,59999,$2)`, tunnel, origin).Scan(&port); err != nil {
			t.Fatal(err)
		}
		return port
	}
	for origin, want := range map[string]int{"127.0.0.1:28565": 28565, "[::1]:28565": 28565} {
		if got := pick(p.ta, origin); got != want {
			t.Fatalf("%s got port %d", origin, got)
		}
	}
	for _, origin := range []string{"127.0.0.1:22", "127.0.0.1:60001", "127.0.0.1:99999", "unix:/run/app.sock", ""} {
		if got := pick(p.ta, origin); got < 10000 || got > 59999 {
			t.Fatalf("%q got port %d outside the range", origin, got)
		}
	}
	if err := p.add(p.ta, 28565); err != nil {
		t.Fatal(err)
	}
	if got := pick(p.tb, "127.0.0.1:28565"); got == 28565 {
		t.Fatal("a number taken in the region was given out")
	}
	p.primary("account", p.b, "managed-only", p.r2)
	p.must(`UPDATE paperboat.tunnels SET entry_region=NULL WHERE id=$1`, p.tb)
	if got := pick(p.tb, "127.0.0.1:28565"); got == 28565 {
		t.Fatal("another tunnel's number was given out in a region DNS does not have yet")
	}
	label := strings.ReplaceAll(p.r2, "_", "-")
	t.Cleanup(func() {
		p.must(`DELETE FROM paperboat.edge_dns_publications WHERE owner_id=$1`, "tunnel_region:"+label)
	})
	p.must(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1||'.example.test','tunnel_region:'||$1,1,'test',now(),1,'["192.0.2.1"]','[{"id":"r1"}]','verified',now(),now())`, label)
	if got := pick(p.tb, "127.0.0.1:28565"); got != 28565 {
		t.Fatalf("the service's number, free in its region: got %d", got)
	}
}

// A region's name and a tunnel's are never the same, whichever comes first.
func TestRegionNamesAndTunnelNamesNeverMeetOnPostgres(t *testing.T) {
	p := newPortPools(t)
	name := func(label string) error {
		return p.exec(`UPDATE paperboat.managed_hostnames SET hostname=$2||'.example.test' WHERE resource_kind='tunnel' AND resource_id=$1`, p.ta, label)
	}
	refused := func(err error, constraint string) {
		t.Helper()
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.ConstraintName != constraint {
			t.Fatalf("want a refusal by %s, got %v", constraint, err)
		}
	}
	refused(name(strings.ReplaceAll(p.r1, "_", "-")), "managed_hostname_reserved")
	refused(name("own-garage-1a2b3c4d"), "managed_hostname_reserved")
	refused(name("own-0123456789abcdef0123456789abcdef"), "managed_hostname_reserved")
	refused(p.exec(`INSERT INTO paperboat.tunnel_address_holds(hostname,tunnel_id,operation_id,kind,until) VALUES($1||'.example.test',$2,'op','incoming',now()+interval '1 minute')`, strings.ReplaceAll(p.r1, "_", "-"), p.ta), "managed_hostname_reserved")
	taken := "ports-name-" + strings.ReplaceAll(p.suffix, "_", "-")
	if err := name(taken); err != nil {
		t.Fatal(err)
	}
	region := func(id string) error {
		return p.exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,$1) ON CONFLICT (id) DO NOTHING`, id)
	}
	refused(region(taken), "operator_regions_label")
	refused(region("own-garage-1a2b3c4d"), "operator_regions_label")
	refused(region(strings.ReplaceAll(p.r1, "ports-one-", "ports_one-")), "operator_regions_label")
	if err := region(p.r1); err != nil {
		t.Fatalf("a region that exists: %v", err)
	}
}

// A tunnel keeps its region, address and numbers when the region loses its last server or leaves the workspace's pair, and gets no
// others there from anybody else.
func TestTunnelKeepsItsRegionAndPortsOnPostgres(t *testing.T) {
	p := newPortPools(t)
	second, server := "ports-lab-"+p.suffix, "shi_ports_lab_"+p.suffix
	p.server(server, "shn_ports_lab_"+p.suffix, second, "team", p.team)
	address := testutil.OwnRegionDomain(t, p.database.SQL(), p.owner, p.team, p.own)
	testutil.OwnRegionDomain(t, p.database.SQL(), p.owner, p.team, second)
	if err := p.edges("team", p.team, "self-hosted-only", p.teamServer, server); err != nil {
		t.Fatal(err)
	}
	p.must(`UPDATE paperboat.tunnels SET entry_region=$2 WHERE id=$1`, p.tteam, p.own)
	if err := p.add(p.tteam, 28601); err != nil {
		t.Fatal(err)
	}
	kept := func(what string) {
		t.Helper()
		if got := p.text(`SELECT id||' '||host FROM paperboat.tunnel_entry_v1($1)`, p.tteam); got != p.own+" "+address {
			t.Fatalf("%s: the tunnel is at %q, want %s %s", what, got, p.own, address)
		}
		for _, port := range []int{28601, 28602} {
			if got := p.pools(p.tteam, port); !strings.Contains(got, "team:"+p.team+":"+p.own) || strings.Contains(got, second) {
				t.Fatalf("%s: port %d is claimed in %q", what, port, got)
			}
		}
	}
	p.must(`UPDATE paperboat.selfhost_installations SET state='removed' WHERE id=$1`, p.teamServer)
	if err := errors.Join(p.edges("team", p.team, "self-hosted-only", server), p.add(p.tteam, 28602)); err != nil {
		t.Fatal(err)
	}
	kept("the region has no server")
	p.primary("team", p.team, "self-hosted-only", second)
	if err := p.edges("team", p.team, "self-hosted-only", server); err != nil {
		t.Fatal(err)
	}
	kept("the region left the pair")
	other := "tun_pool_t2_" + p.suffix
	p.must(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id,entry_region)
 SELECT $1,account_id,$1,'endpoint_'||gen_random_uuid()::text,'https://'||md5($1)||'.example.test',created_by_host_id,created_by_actor_id,'paused',owner_team_id,entry_region FROM paperboat.tunnels WHERE id=$2`, other, p.tteam)
	if err := p.add(other, 28601); err != nil {
		t.Fatalf("a new tunnel goes to a region with a server, where the number is free: %v", err)
	}
	if got := p.text(`SELECT entry_region FROM paperboat.tunnels WHERE id=$1`, other); got != second {
		t.Fatalf("a new tunnel is in %s", got)
	}
	p.must(`UPDATE paperboat.selfhost_installations SET state='active' WHERE id=$1`, p.teamServer)
	if err := p.edges("team", p.team, "self-hosted-only", server, p.teamServer); err != nil {
		t.Fatal(err)
	}
	kept("a server is back")
	if got := p.pools(p.tteam, 28602); got != "node:"+p.teamServer+",team:"+p.team+":"+p.own {
		t.Fatalf("a server is back: claimed in %q", got)
	}

	if err := p.edges("account", p.a, "self-hosted-only", p.teamServer, server); err != nil {
		t.Fatal(err)
	}
	// Out of the team: its servers are no region of theirs any more.
	p.must(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, p.team, p.a)
	var left int
	if err := p.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.own_tunnel_regions_v1('account',$1)`, p.a).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a former member still has %d of the team's regions (%v)", left, err)
	}
}

// A member who leaves the team and comes back keeps every number claimed wherever it is served.
func TestLeavingAndRejoiningATeamKeepsPortsClaimedOnPostgres(t *testing.T) {
	p := newPortPools(t)
	member := func(active bool) {
		t.Helper()
		p.must(`UPDATE paperboat.team_members SET active=$3 WHERE team_id=$1 AND account_id=$2`, p.team, p.a, active)
	}
	want := "account:" + p.a + ":" + p.own + ",node:" + p.teamServer
	claimed := func(ports ...int) {
		t.Helper()
		for _, port := range ports {
			if got := p.pools(p.ta, port); got != want {
				t.Fatalf("port %d is claimed in %q, want %q", port, got, want)
			}
		}
	}
	if err := errors.Join(p.edges("account", p.a, "self-hosted-only", p.teamServer), p.add(p.ta, 28611)); err != nil {
		t.Fatal(err)
	}
	claimed(28611)
	member(false)
	if facts, err := p.repository.HealthFacts(t.Context(), p.a, p.ta, p.now); err != nil || !facts.NoRegion {
		t.Fatalf("no edge is left for the tunnel: %+v, %v", facts, err)
	}
	if err := p.add(p.ta, 28612); err == nil {
		t.Fatal("a port was added outside the team, where the tunnel has no node")
	}
	member(true)
	if err := p.database.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error { return chooseEntryRegionTx(ctx, tx, p.ta, p.own) }); err != nil {
		t.Fatal(err)
	}
	if err := p.add(p.ta, 28612); err != nil {
		t.Fatal(err)
	}
	claimed(28611, 28612)
	// With a server of their own in the same region the tunnel stays there, and the team's servers serve it again after the return.
	server := "shi_ports_a_" + p.suffix
	p.server(server, "shn_ports_a_"+p.suffix, p.own, "account", p.a)
	if err := p.edges("account", p.a, "self-hosted-only", p.teamServer, server); err != nil {
		t.Fatal(err)
	}
	member(false)
	if err := p.add(p.ta, 28613); err != nil {
		t.Fatal(err)
	}
	member(true)
	nodes := []string{"node:" + p.teamServer, "node:" + server}
	slices.Sort(nodes)
	want = "account:" + p.a + ":" + p.own + "," + strings.Join(nodes, ",")
	claimed(28611, 28612, 28613)
}
