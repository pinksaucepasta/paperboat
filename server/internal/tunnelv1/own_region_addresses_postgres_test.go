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

// A TCP or UDP tunnel on own edges is at <region>.<domain>, which has to be in DNS first, and stays there whatever happens to its DNS or
// the workspace's other domains. It is never at an edge's IP address.
func TestOwnRegionAddressesOnPostgres(t *testing.T) {
	p := newPortPools(t)
	stamp := strings.ToLower(strings.ReplaceAll(p.suffix, "_", "-"))
	first, later := "a-"+stamp+".example.net", "b-"+stamp+".example.net"
	second, server := "ports-lab-"+p.suffix, "shi_ports_lab_"+p.suffix
	label, lab := strings.ReplaceAll(p.own, "_", "-"), strings.ReplaceAll(second, "_", "-")
	p.server(server, "shn_ports_lab_"+p.suffix, second, "team", p.team)
	p.must(`DELETE FROM paperboat.workspace_domains WHERE owner_team_id=$1`, p.team) // the fixture's
	p.must(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id)
 VALUES('rte_web_'||$2,$1,'web','http','managed','web.example.test','http','127.0.0.1:9000',false,'t','t')`, p.tteam, p.suffix)
	p.primary("team", p.team, "self-hosted-only", p.own, second)
	announced := func(what, host string) {
		t.Helper()
		if got := p.text(`SELECT paperboat.tunnel_region_host_v1('team',$1,$2,true,'example.test')`, p.team, p.own); got != host {
			t.Fatalf("%s: a new tunnel is announced at %q, want %q", what, got, host)
		}
	}
	at := func(what, host string) {
		t.Helper()
		if got := p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam); got != host {
			t.Fatalf("%s: the address is %q, want %q", what, got, host)
		}
	}
	needsDomain := func(err error, words string) {
		t.Helper()
		if err = translate(err); !errors.Is(err, ErrOwnDomainRequired) || !strings.Contains(err.Error(), words) {
			t.Fatalf("want a refusal with %q, got %v", words, err)
		}
	}
	inDNS := func(base string, records ...string) {
		p.must(`UPDATE paperboat.workspace_domains SET observed_records=to_jsonb(string_to_array($2,'|')) WHERE hostname=$1`, base, strings.Join(records, "|"))
	}
	mark := p.text(`SELECT paperboat.tunnel_region_label_v1('team',$1,$2,true)`, p.team, p.own)
	target := p.text(`SELECT hostname FROM paperboat.edge_dns_publications WHERE owner_id='tunnel_region:'||$1`, mark)
	record := func(base string) string { return label + "." + base + " CNAME " + target }

	// On Paperboat's edges with a port: own edges need the domain first, and a refused change leaves everything as it was.
	if err := p.edges("team", p.team, "managed-only"); err != nil {
		t.Fatal(err)
	}
	if err := p.add(p.tteam, 28801); err != nil {
		t.Fatal(err)
	}
	before := p.text(`SELECT host FROM paperboat.tunnel_entry_v1($1)`, p.tteam)
	own := func() error { return p.edges("team", p.team, "self-hosted-only", p.teamServer, server) }
	needsDomain(own(), "Add one on the Domains page")
	at("a refused change", before)
	p.domain(p.tteam, first)
	p.domain(p.tteam, later)
	announced("a domain without the record", "")
	needsDomain(own(), "DNS record of "+label+"."+first)
	inDNS(first, "*."+first+" A 192.0.2.1", label+"."+first+" CNAME elsewhere.example.net")
	announced("a wildcard and a wrong record", "")
	inDNS(first, label+"."+first+" CNAME "+mark+".example.test")
	announced("a record to the shared tunnel domain", "")
	inDNS(later, record(later))
	announced("the record under one domain", label+"."+later)
	if err := own(); err != nil {
		t.Fatal(err)
	}
	at("on own edges", label+"."+later)
	port := p.text(`SELECT public_tcp_port::text FROM paperboat.tunnel_routes WHERE tunnel_id=$1 AND protocol='tcp'`, p.tteam)
	if err := p.add(p.tteam, 28802); err != nil {
		t.Fatal(err)
	}

	// From here on nothing moves it.
	inDNS(first, record(first))
	announced("the record under both", label+"."+first)
	at("another domain is ready", label+"."+later)
	inDNS(first, "*."+first+" A 192.0.2.1")
	inDNS(later, "*."+later+" A 192.0.2.1")
	at("the records are gone", label+"."+later)
	p.must(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '1 minute' WHERE id=$1`, "shn_ports_"+p.suffix)
	if err := errors.Join(own(), p.add(p.tteam, 28803)); err != nil {
		t.Fatalf("one more port while the region is down and DNS is gone: %v", err)
	}
	at("no edge serves", label+"."+later)
	if got := p.text(`SELECT string_agg(DISTINCT public_tcp_port::text,',' ORDER BY public_tcp_port::text) FROM paperboat.tunnel_routes WHERE tunnel_id=$1 AND protocol='tcp' AND public_tcp_port NOT IN (28802,28803)`, p.tteam); got != port {
		t.Fatalf("the port changed from %s to %s", port, got)
	}
	uses, err := p.database.Queries().ListWorkspaceDomainUses(t.Context(), []string{p.text(`SELECT id FROM paperboat.workspace_domains WHERE hostname=$1`, later)})
	if err != nil || len(uses) != 1 || uses[0].ResourceID != p.tteam || uses[0].Hostname != label+"."+later {
		t.Fatalf("uses of the domain: %+v, %v", uses, err)
	}
	inDNS(first, record(first))
	inDNS(later, record(later))

	// The region's name is for ports: a website cannot take it. One that had it before there was such a region keeps it.
	err = p.webName(p.tteam, first, label+"."+first)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.ConstraintName != "custom_hostname_region" || !errors.Is(translate(err), ErrRegionHostname) {
		t.Fatalf("a web name that is the region's: %v", err)
	}
	if err := p.webName(p.tteam, first, "www."+first); err != nil {
		t.Fatal(err)
	}
	p.must(`UPDATE paperboat.tunnel_domains SET hostname=$2 WHERE hostname=$1`, "www."+first, label+"."+first)
	announced("a website has the name under the first domain", label+"."+later)
	// Nor is a record for it asked for, which would send that web name to one region's edges only. The others are asked for also while the
	// workspace uses Paperboat's edges, so that they are there when it changes.
	records := func(what string) {
		t.Helper()
		domains, err := workspacedomain.New(p.database, workspacedomain.Config{ChallengeZone: "challenges.example.test", RoutingBase: "targets.example.test"}).
			List(workspace.WithContext(t.Context(), workspace.Scope{ID: p.team, TeamID: p.team}), p.a)
		if err != nil || len(domains) != 2 {
			t.Fatalf("%s: domains = %+v, %v", what, domains, err)
		}
		for i, want := range [][]string{{lab + "." + first}, {lab + "." + later, label + "." + later}} {
			var got []string
			for _, r := range domains[i].Records {
				if r.Purpose == "region_routing" {
					got = append(got, r.Name)
				}
			}
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Fatalf("%s: region records of %s are %v, want %v", what, domains[i].Hostname, got, want)
			}
		}
	}
	records("on own edges")
	if err := p.edges("team", p.team, "managed-only"); err != nil {
		t.Fatal(err)
	}
	if got := p.text(`SELECT count(*)::text FROM paperboat.tunnel_entry_domains WHERE tunnel_id=$1`, p.tteam); got != "0" {
		t.Fatal("a tunnel on Paperboat's edges still holds a domain")
	}
	records("on Paperboat's edges")
}
