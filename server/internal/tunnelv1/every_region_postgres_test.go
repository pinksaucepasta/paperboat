package tunnelv1

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// name binds hostname, under the verified domain base of the tunnel's workspace, to a route of tunnel.
func (p *portPools) name(tunnel, base, hostname string, portOnly bool) error {
	return p.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id,port_only)
 SELECT 'dom_'||md5($1||$3),t.account_id,t.id,r.id,$3,'exact','x','x','none','not_applicable','ready','clear','wsd_'||left(md5($2),20),$4
 FROM paperboat.tunnels t JOIN LATERAL (SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=t.id AND (protocol IN ('tcp','udp'))=$4 ORDER BY id LIMIT 1) r ON true WHERE t.id=$1`, tunnel, base, hostname, portOnly)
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

// On own edges with a verified domain a tunnel's address is <region>.<domain>, the first domain by name. The region's name is
// for ports: a web tunnel cannot take it, and where one has it already the address is the one under Paperboat's domain.
func TestOwnEdgesUseYourDomainOnPostgres(t *testing.T) {
	p := newPortPools(t)
	stamp := strings.ToLower(strings.ReplaceAll(p.suffix, "_", "-"))
	first, later := "a-"+stamp+".example.net", "b-"+stamp+".example.net"
	label := strings.ReplaceAll(p.own, "_", "-")
	p.must(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_web_'||$2,$1,'web','http','managed','web.example.test','http','127.0.0.1:9000',false,'t','t')`, p.tteam, p.suffix)
	if err := errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer), p.add(p.tteam, 28801)); err != nil {
		t.Fatal(err)
	}
	host := func() string { return p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam) }
	if got := host(); !strings.HasPrefix(got, "own-") || !strings.HasSuffix(got, ".example.test") {
		t.Fatalf("without a domain: %q", got)
	}
	p.domain(p.tteam, later)
	if got := host(); got != label+"."+later {
		t.Fatalf("with a domain: %q", got)
	}
	p.domain(p.tteam, first)
	if got := host(); got != label+"."+first || p.text(`SELECT paperboat.tunnel_listen_region_v1($1)`, p.tteam) != "*" {
		t.Fatalf("with two domains: %q", got)
	}
	err := p.name(p.tteam, first, label+"."+first, false)
	if !refusedBy(err, "custom_hostname_region") || !errors.Is(translate(err), ErrRegionHostname) {
		t.Fatalf("a web name that is the region's: %v", err)
	}
	if err := errors.Join(p.name(p.tteam, first, "www."+first, false), p.name(p.tteam, first, label+"."+first, true)); err != nil {
		t.Fatalf("another web name, and the region's for a port: %v", err)
	}
	// One that had the name before there was such a region keeps it.
	p.must(`UPDATE paperboat.tunnel_domains SET deleted_at=now() WHERE hostname=$1`, label+"."+first)
	p.must(`UPDATE paperboat.tunnel_domains SET hostname=$2 WHERE hostname=$1`, "www."+first, label+"."+first)
	if got := host(); !strings.HasPrefix(got, "own-") {
		t.Fatalf("a web tunnel's name was given as the address of ports: %q", got)
	}
}
