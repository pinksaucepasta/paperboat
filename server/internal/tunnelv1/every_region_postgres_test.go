package tunnelv1

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

// nameSQL binds $3, under the verified domain $2 of the tunnel's workspace, to a route of tunnel $1.
const nameSQL = `INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id,port_only)
 SELECT 'dom_'||md5($1||$3),t.account_id,t.id,r.id,$3,'exact','x','x','none','not_applicable','ready','clear','wsd_'||left(md5($2),20),$4
 FROM paperboat.tunnels t JOIN LATERAL (SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=t.id AND (protocol IN ('tcp','udp'))=$4 ORDER BY id LIMIT 1) r ON true WHERE t.id=$1`

// name binds hostname, under the verified domain base of the tunnel's workspace, to a route of tunnel.
func (p *portPools) name(tunnel, base, hostname string, portOnly bool) error {
	return p.exec(nameSQL, tunnel, base, hostname, portOnly)
}

// domain gives the workspace of tunnel a verified domain.
func (p *portPools) domain(tunnel, base string) {
	p.t.Helper()
	p.must(`INSERT INTO paperboat.workspace_domains(id,account_id,owner_team_id,hostname,challenge_reference,ownership_state,created_by_actor_id)
 SELECT 'wsd_'||left(md5($2),20),account_id,owner_team_id,$2,'x','verified',account_id FROM paperboat.tunnels WHERE id=$1`, tunnel, base)
	p.t.Cleanup(func() {
		p.must(`DELETE FROM paperboat.tunnel_domains WHERE workspace_domain_id='wsd_'||left(md5($1),20)`, base)
		p.must(`DELETE FROM paperboat.workspace_domains WHERE hostname=$1`, base)
	})
}

func (p *portPools) text(q string, args ...any) (out string) {
	p.t.Helper()
	if err := p.database.SQL().QueryRowContext(p.t.Context(), q, args...).Scan(&out); err != nil {
		p.t.Fatalf("%v: %s", err, q)
	}
	return out
}

func refusedBy(err error, constraint string) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.ConstraintName == constraint
}

// A tunnel with a name on its owner's domain has its number in every region of Paperboat's, also in one added later, and gives the
// others back with its last name. While another tunnel has the number somewhere the name is refused and nothing changes.
func TestANameOnYourDomainTakesThePortInEveryRegionOnPostgres(t *testing.T) {
	p := newPortPools(t)
	base := "acme-" + strings.ToLower(p.suffix) + ".example.net"
	p.domain(p.ta, base)
	p.primary("account", p.b, "managed-only", p.r2)
	if err := errors.Join(p.add(p.ta, 28701), p.add(p.tb, 28701)); err != nil {
		t.Fatalf("one number in two regions: %v", err)
	}
	listens := func() string {
		return p.text(`SELECT paperboat.tunnel_listen_region_v1($1)`, p.ta)
	}
	err := p.name(p.ta, base, "play."+base, true)
	if !refusedBy(err, "tunnel_public_ports_every_region") || !errors.Is(translate(err), ErrPublicPortTaken) || !strings.Contains(translate(err).Error(), "Port 28701 is taken by another tunnel in another region") {
		t.Fatalf("a name for a number another region has given away: %v", err)
	}
	if got := p.pools(p.ta, 28701); got != p.r1 || listens() != p.r1 {
		t.Fatalf("a refused name moved the claim: %q, listens in %q", got, listens())
	}

	p.drop(p.tb)
	if err := errors.Join(p.name(p.ta, base, "play."+base, true), p.name(p.ta, base, "game."+base, true)); err != nil {
		t.Fatal(err)
	}
	claimed := func(regions ...string) {
		t.Helper()
		got := strings.Split(p.pools(p.ta, 28701), ",")
		for _, region := range regions {
			if !strings.Contains(","+strings.Join(got, ",")+",", ","+region+",") {
				t.Fatalf("claimed in %v, want %s too", got, region)
			}
		}
	}
	claimed(p.r1, p.r2)
	if listens() != "*" {
		t.Fatalf("listens in %q", listens())
	}
	if err := p.add(p.tb, 28701); !portRefused(err) {
		t.Fatalf("a number claimed everywhere was given away in another region: %v", err)
	}

	// A region made later has the number from its start, over one held there from an earlier region of the name. It can be deleted.
	third := "ports-three-" + p.suffix
	p.must(`INSERT INTO paperboat.tunnel_public_ports(port,pool,tunnel_id,owner,released_at) VALUES(28701,$1,$2,'account:'||$3,now())`, third, p.tb, p.b)
	p.must(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, third)
	claimed(p.r1, p.r2, third)
	p.must(`DELETE FROM paperboat.operator_regions WHERE id=$1`, third)
	if got := p.pools(p.ta, 28701); strings.Contains(got, third) {
		t.Fatalf("a deleted region keeps a claim: %q", got)
	}

	// A number for a tunnel that gets a name next is free in every region.
	if err := p.add(p.tb, 28702); err != nil {
		t.Fatal(err)
	}
	if got := p.text(`SELECT paperboat.free_public_port_v1($1,10000,59999,'127.0.0.1:28702',true)::text`, p.ta); got == "28702" {
		t.Fatal("a number taken in another region was given to a tunnel that gets a name")
	}

	p.must(`UPDATE paperboat.tunnel_domains SET deleted_at=now() WHERE hostname=$1`, "play."+base)
	claimed(p.r1, p.r2)
	p.must(`UPDATE paperboat.tunnel_domains SET deleted_at=now() WHERE hostname=$1`, "game."+base)
	if got := p.pools(p.ta, 28701); got != p.r1 || listens() != p.r1 {
		t.Fatalf("after the last name: claimed in %q, listens in %q", got, listens())
	}
	if err := p.add(p.tb, 28701); !portRefused(err) {
		t.Fatalf("the number was given away within the day it is held: %v", err)
	}
}

// A region made while a tunnel gets its name, by a transaction that is not serializable (enrolling a node, selfhost.reserve), is not
// missed: the name's transaction, whose snapshot is older, fails with a conflict that InTx replays, and then has the number there too.
func TestARegionMadeWhileATunnelGetsItsNameIsNotMissedOnPostgres(t *testing.T) {
	p := newPortPools(t)
	base := "race-" + strings.ToLower(strings.ReplaceAll(p.suffix, "_", "-")) + ".example.net"
	p.domain(p.ta, base)
	if err := p.add(p.ta, 28711); err != nil {
		t.Fatal(err)
	}
	third, attempts := "ports-race-"+p.suffix, 0
	if err := p.database.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		attempts++
		var started int
		if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&started); err != nil { // takes the snapshot
			return err
		}
		if attempts == 1 {
			p.must(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,$1,true)`, third)
		}
		_, err := tx.Exec(ctx, nameSQL, p.ta, base, "play."+base, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := p.pools(p.ta, 28711); !strings.Contains(got, third) || attempts < 2 {
		t.Fatalf("claimed in %q after %d attempts, want %s too", got, attempts, third)
	}
}

// On own edges a tunnel's address is <region>.<domain> when DNS had the region's record there as it was made, else the region's name under
// Paperboat's domain, which it keeps; either way the number is its region's alone. The region's name is for ports: a web tunnel cannot take it, and where one has
// it already the address is Paperboat's. Any other name under the domain takes the number in every own region.
func TestOwnEdgesUseYourDomainOnPostgres(t *testing.T) {
	p := newPortPools(t)
	stamp := strings.ToLower(strings.ReplaceAll(p.suffix, "_", "-"))
	first, later := "a-"+stamp+".example.net", "b-"+stamp+".example.net"
	label := strings.ReplaceAll(p.own, "_", "-")
	second, server := "ports-lab-"+p.suffix, "shi_ports_lab_"+p.suffix
	p.server(server, "shn_ports_lab_"+p.suffix, second, "team", p.team)
	p.must(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_web_'||$2,$1,'web','http','managed','web.example.test','http','127.0.0.1:9000',false,'t','t')`, p.tteam, p.suffix)
	p.primary("team", p.team, "self-hosted-only", p.own, second)
	other := "tun_pool_t2_" + p.suffix
	p.must(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id,entry_region)
 SELECT $1,account_id,$1,'endpoint_'||gen_random_uuid()::text,'https://'||md5($1)||'.example.test',created_by_host_id,created_by_actor_id,'paused',owner_team_id,$3 FROM paperboat.tunnels WHERE id=$2`, other, p.tteam, second)
	if err := errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer, server), p.add(p.tteam, 28801), p.add(other, 28801)); err != nil {
		t.Fatalf("one number in two own regions: %v", err)
	}
	// host is a new tunnel's: the first one is made again.
	host := func() string {
		p.must(`UPDATE paperboat.tunnels SET entry_region=NULL WHERE id=$1`, p.tteam)
		p.must(`UPDATE paperboat.tunnels SET entry_region=$2 WHERE id=$1`, p.tteam, p.own)
		got := p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam)
		if announced := p.text(`SELECT paperboat.tunnel_region_host_v1('team',$1,$2,true,'example.test')`, p.team, p.own); got != announced {
			t.Fatalf("a new tunnel's host is %q, announced was %q", got, announced)
		}
		return got
	}
	kept := func() string { return p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam) }
	ours := host()
	if !strings.HasPrefix(ours, "own-") || !strings.HasSuffix(ours, ".example.test") {
		t.Fatalf("without a domain: %q", ours)
	}
	inDNS := func(base, target string) {
		p.must(`UPDATE paperboat.workspace_domains SET observed_records=jsonb_build_array('*.'||$1||' A 192.0.2.1',$2||'.'||$1||' CNAME '||$3) WHERE hostname=$1`, base, label, target)
	}
	p.domain(p.tteam, first)
	p.domain(p.tteam, later)
	inDNS(first, "elsewhere.example.net")
	if got := host(); got != ours {
		t.Fatalf("without the region's record in DNS: %q", got)
	}
	inDNS(later, ours)
	if got := kept(); got != ours {
		t.Fatalf("the record in DNS changed the address of a tunnel made before it: %q", got)
	}
	if got := host(); got != label+"."+later {
		t.Fatalf("with the record under one domain: %q", got)
	}
	inDNS(first, ours)
	if got := kept(); got != label+"."+later {
		t.Fatalf("a second domain changed an address: %q", got)
	}
	if got := host(); got != label+"."+first || p.text(`SELECT paperboat.tunnel_listen_region_v1($1)`, p.tteam) != p.own {
		t.Fatalf("with the record under both: %q", got)
	}

	err := p.name(p.tteam, first, label+"."+first, false)
	if !refusedBy(err, "custom_hostname_region") || !errors.Is(translate(err), ErrRegionHostname) {
		t.Fatalf("a web name that is the region's: %v", err)
	}
	if err := p.name(p.tteam, first, "play."+first, true); !refusedBy(err, "tunnel_public_ports_every_region") {
		t.Fatalf("another name while the other region has the number: %v", err)
	}
	p.drop(other)
	if err := errors.Join(p.name(p.tteam, first, "www."+first, false), p.name(p.tteam, first, "play."+first, true)); err != nil {
		t.Fatal(err)
	}
	if got, want := p.pools(p.tteam, 28801), "team:"+p.team+":"+second+",team:"+p.team+":"+p.own; got != want || p.text(`SELECT paperboat.tunnel_listen_region_v1($1)`, p.tteam) != "*" {
		t.Fatalf("with a name of its own: claimed in %q, want %q", got, want)
	}
	p.must(`UPDATE paperboat.tunnel_domains SET deleted_at=now() WHERE hostname=$1`, "play."+first)
	if got, want := p.pools(p.tteam, 28801), "team:"+p.team+":"+p.own; got != want {
		t.Fatalf("after that name: claimed in %q, want %q", got, want)
	}
	inDNS(first, "elsewhere.example.net")
	if got := kept(); got != ours {
		t.Fatalf("the address after its record left DNS: %q", got)
	}
	inDNS(first, ours)
	// A web tunnel that had the region's name before there was such a region keeps it.
	p.must(`UPDATE paperboat.tunnel_domains SET hostname=$2 WHERE hostname=$1`, "www."+first, label+"."+first)
	if got := host(); got != label+"."+later {
		t.Fatalf("a web tunnel's name was given as the address of ports: %q", got)
	}
	// Nor is a record for it asked for, which would send that web name to one region's edges only.
	domains, err := workspacedomain.New(p.database, workspacedomain.Config{ChallengeZone: "challenges.example.test", RoutingBase: "example.test"}).
		List(workspace.WithContext(t.Context(), workspace.Scope{ID: p.team, TeamID: p.team}), p.text(`SELECT account_id FROM paperboat.tunnels WHERE id=$1`, p.tteam))
	if err != nil || len(domains) != 2 {
		t.Fatalf("domains = %+v, %v", domains, err)
	}
	lab := strings.ReplaceAll(second, "_", "-")
	for i, want := range [][]string{{lab + "." + first}, {label + "." + later, lab + "." + later}} {
		var got []string
		for _, r := range domains[i].Records {
			if r.Purpose == "region_routing" {
				got = append(got, r.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("region records of %s are %v, want %v", domains[i].Hostname, got, want)
		}
	}
}
