package tunnelv1

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
)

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

// webName binds hostname, under the verified domain base of the tunnel's workspace, to the tunnel's website.
func (p *portPools) webName(tunnel, base, hostname string) error {
	return p.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id)
 SELECT 'dom_'||md5($1||$3),t.account_id,t.id,r.id,$3,'exact','x','x','none','not_applicable','ready','clear','wsd_'||left(md5($2),20)
 FROM paperboat.tunnels t JOIN paperboat.tunnel_routes r ON r.tunnel_id=t.id AND r.protocol='http' WHERE t.id=$1`, tunnel, base, hostname)
}

// TCP and UDP tunnels on own edges are at <region>.<domain> while DNS has the region's record there, else at the IP address of the
// region's first edge that serves. The address of a tunnel that exists follows; its number never changes.
func TestOwnRegionAddressesOnPostgres(t *testing.T) {
	p := newPortPools(t)
	stamp := strings.ToLower(strings.ReplaceAll(p.suffix, "_", "-"))
	first, later := "a-"+stamp+".example.net", "b-"+stamp+".example.net"
	label := strings.ReplaceAll(p.own, "_", "-")
	second, server := "ports-lab-"+p.suffix, "shi_ports_lab_"+p.suffix
	node, spareNode := "shn_ports_"+p.suffix, "shn_ports_spare_"+p.suffix
	p.server(server, "shn_ports_lab_"+p.suffix, second, "team", p.team)
	p.server("shi_ports_spare_"+p.suffix, spareNode, p.own, "team", p.team)
	p.must(`UPDATE paperboat.selfhost_installations SET created_at=now()+interval '1 hour' WHERE node_id=$1`, spareNode)
	p.must(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_web_'||$2,$1,'web','http','managed','web.example.test','http','127.0.0.1:9000',false,'t','t')`, p.tteam, p.suffix)
	p.primary("team", p.team, "self-hosted-only", p.own, second)
	other := "tun_pool_t2_" + p.suffix
	p.must(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state,owner_team_id,entry_region)
 SELECT $1,account_id,$1,'endpoint_'||gen_random_uuid()::text,'https://'||md5($1)||'.example.test',created_by_host_id,created_by_actor_id,'paused',owner_team_id,$3 FROM paperboat.tunnels WHERE id=$2`, other, p.tteam, second)
	if err := errors.Join(p.edges("team", p.team, "self-hosted-only", p.teamServer, server, "shi_ports_spare_"+p.suffix), p.add(p.tteam, 28801), p.add(other, 28801)); err != nil {
		t.Fatalf("one number in two own regions: %v", err)
	}
	want := func(what, host string) {
		t.Helper()
		if got := p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam); got != host {
			t.Fatalf("%s: the address is %q, want %q", what, got, host)
		}
		if got := p.text(`SELECT paperboat.tunnel_region_host_v1('team',$1,$2,true,'example.test')`, p.team, p.own); got != host {
			t.Fatalf("%s: a new tunnel is announced at %q, want %q", what, got, host)
		}
		if got := p.pools(p.tteam, 28801); got != "node:"+p.teamServer+",node:shi_ports_spare_"+p.suffix+",team:"+p.team+":"+p.own {
			t.Fatalf("%s: the number is claimed in %q", what, got)
		}
	}
	ip := func(node, v4, v6 string) {
		p.must(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4=NULLIF($2,'')::inet,public_ingress_ipv6=NULLIF($3,'')::inet,public_ingress_verified_at=CASE WHEN $2||$3<>'' THEN now() END WHERE id=$1`, node, v4, v6)
	}
	serves := func(node string, yes bool) {
		p.must(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()+CASE WHEN $2 THEN interval '10 minutes' ELSE interval '-1 minute' END WHERE id=$1`, node, yes)
	}
	const older, spare, older6, spare6 = "192.0.2.11", "192.0.2.12", "2001:db8::11", "2001:db8::12"
	ip(node, older, older6)
	ip(spareNode, spare, spare6)
	want("the first edge added", older)
	serves(node, false)
	want("the first edge is down", spare)
	serves(spareNode, false)
	want("no edge serves", older)
	serves(node, true)
	serves(spareNode, true)
	reachable := func(node string, yes bool) {
		p.must(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_failed_at=CASE WHEN NOT $2 THEN now() END WHERE id=$1`, node, yes)
	}
	up := func() string {
		return p.text(`SELECT concat(e.online,' ',(SELECT r.online FROM paperboat.own_tunnel_regions_v1('team',$2) r WHERE r.id=e.id)) FROM paperboat.tunnel_entry_v1($1) e`, p.tteam, p.team)
	}
	reachable(node, false)
	want("the first edge does not answer from outside", spare)
	if got := up(); got != "t t" {
		t.Fatalf("one edge still answers: online = %q", got)
	}
	reachable(spareNode, false)
	want("no edge answers from outside", "")
	if got := up(); got != "f f" {
		t.Fatalf("no edge answers: online = %q", got)
	}
	reachable(node, true)
	reachable(spareNode, true)
	ip(node, "", older6)
	want("the first edge has IPv6 only", spare)
	ip(spareNode, "", spare6)
	want("no edge has IPv4", older6)
	ip(node, "", "")
	ip(spareNode, "", "")
	want("no checked address", "")
	ip(node, older, "")

	inDNS := func(base string, records ...string) {
		p.must(`UPDATE paperboat.workspace_domains SET observed_records=to_jsonb(string_to_array($2,'|')) WHERE hostname=$1`, base, strings.Join(records, "|"))
	}
	mark := p.text(`SELECT paperboat.tunnel_region_label_v1('team',$1,$2,true)`, p.team, p.own)
	target := mark + ".targets.example.test"
	p.must(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1,'tunnel_region:'||$2,1,'test',now(),1,'["192.0.2.11"]','[]','verified',now(),now())`, target, mark)
	t.Cleanup(func() { p.must(`DELETE FROM paperboat.edge_dns_publications WHERE hostname=$1`, target) })
	record := func(base string) string { return label + "." + base + " CNAME " + target }
	p.domain(p.tteam, first)
	p.domain(p.tteam, later)
	want("a domain without the record", older)
	inDNS(first, "*."+first+" A 192.0.2.1", label+"."+first+" CNAME elsewhere.example.net")
	want("a wildcard and a wrong record", older)
	inDNS(first, label+"."+first+" CNAME "+mark+".example.test")
	want("a record to the shared tunnel domain", older)
	inDNS(later, record(later))
	want("the record under one domain", label+"."+later)
	inDNS(first, record(first))
	want("the record under both", label+"."+first)
	inDNS(first, "*."+first+" A 192.0.2.1")
	inDNS(later, "*."+later+" A 192.0.2.1")
	want("the records gone", older)
	inDNS(first, record(first))
	inDNS(later, record(later))

	// The region's name is for ports: a website cannot take it. One that had it before there was such a region keeps it.
	err := p.webName(p.tteam, first, label+"."+first)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.ConstraintName != "custom_hostname_region" || !errors.Is(translate(err), ErrRegionHostname) {
		t.Fatalf("a web name that is the region's: %v", err)
	}
	if err := p.webName(p.tteam, first, "www."+first); err != nil {
		t.Fatal(err)
	}
	p.must(`UPDATE paperboat.tunnel_domains SET hostname=$2 WHERE hostname=$1`, "www."+first, label+"."+first)
	want("a website has the name under the first domain", label+"."+later)
	// Nor is a record for it asked for, which would send that web name to one region's edges only.
	domains, err := workspacedomain.New(p.database, workspacedomain.Config{ChallengeZone: "challenges.example.test", RoutingBase: "targets.example.test"}).
		List(workspace.WithContext(t.Context(), workspace.Scope{ID: p.team, TeamID: p.team}), p.a)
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
