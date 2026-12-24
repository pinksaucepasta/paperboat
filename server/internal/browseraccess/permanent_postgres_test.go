package browseraccess

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func (f *privatePolicyFixture) tunnels() *tunnelv1.Service {
	f.t.Helper()
	repository, err := tunnelv1.NewRepository(f.store)
	if err != nil {
		f.t.Fatal(err)
	}
	service, err := tunnelv1.NewService(repository, tunnelv1.Config{
		EndpointBuilder: func(string, string) (string, error) { return "", errors.New("a tunnel keeps its address") },
		CursorKey:       []byte(strings.Repeat("k", 32)),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return service
}

// makeLasting takes the time limit off a temporary tunnel. The key names the attempt.
func (f *privatePolicyFixture) makeLasting(actor, id, name, key string) error {
	f.t.Helper()
	return f.makeLastingIn(f.ctx, actor, id, name, key)
}

func (f *privatePolicyFixture) makeLastingIn(ctx context.Context, actor, id, name, key string) error {
	f.t.Helper()
	result, err := f.tunnels().MakeLasting(ctx, tunnelapi.RequestContext{
		Actor:     tunnelapi.Actor{AccountID: actor, ActorID: actor, Role: "user", Scopes: []string{"tunnels:write"}},
		RequestID: "request_" + key, CorrelationID: "correlation_" + key,
	}, id, name, tunnelv1.MutationInput{IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(id + name))})
	if err == nil && result.Tunnel.ID != id {
		f.t.Fatalf("made lasting as %q, want the same tunnel %q", result.Tunnel.ID, id)
	}
	return err
}

func (f *privatePolicyFixture) text(query string, args ...any) (value string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(f.ctx, query, args...).Scan(&value); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
	return value
}

func (f *privatePolicyFixture) want(what, want, query string, args ...any) {
	f.t.Helper()
	if got := f.text(query, args...); got != want {
		f.t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// leaseState is what a temporary tunnel's lease and its own endpoint say.
const leaseState = `SELECT coalesce((SELECT CASE WHEN l.converted_at IS NULL THEN 'temporary' WHEN l.serves_until IS NULL THEN 'both' ELSE 'draining' END
 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=$1),'none')||' '||(SELECT desired_state FROM paperboat.endpoints WHERE tunnel_id=$1 AND kind='lease')`

// A temporary tunnel made permanent keeps its id, address, people, IP rules, domain and certificate, and nobody is signed
// out: its temporary route serves until the edges serve the lasting one, and a sign-in is good on both.
func TestMakeLastingPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.leased("perm", "private", "")
	route := leasedRoute(id)
	label, _, _ := strings.Cut(host, ".")
	domain, name := "domain_"+f.suffix, "app-"+f.suffix+".example.test"
	f.exec(`UPDATE paperboat.tunnels SET expires_at=now()+interval '30 minutes' WHERE id=$1`, id)
	f.exec(`UPDATE paperboat.tunnel_routes SET preserve_host=false,host_override='app.test' WHERE id=$1`, route)
	f.exec(`UPDATE paperboat.runtime_carrier_attachments SET agent_capabilities=ARRAY['endpoints','tunnel_endpoints'] WHERE machine_id=$1`, f.machine)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET tunnel_endpoints_epoch=process_epoch,region='test',failure_domain='test',roles=ARRAY['edge'],transports=ARRAY['http3','http2'],capacity_observed_at=now(),registry_expires_at=now()+interval '1 hour' WHERE id=(SELECT edge_node_id FROM paperboat.endpoint_edge_assignments WHERE route_id=$1)`, id)
	f.exec(`INSERT INTO paperboat.access_ip_rules(resource_kind,resource_id,allow_cidrs,updated_by) VALUES('tunnel',$1,ARRAY['192.0.2.0/24'],$2)`, id, f.owner)
	f.exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+f.suffix, f.owner, name)
	f.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,certificate_reference,certificate_expires_at,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$3,$4,$5,'exact','dns:test','edge.example.test','managed','ready','reference',now()+interval '60 days','ready','clear',$6)`, domain, f.owner, id, route, name, "wsd_"+f.suffix)
	if _, err := f.set("tunnel", id, route, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	guest, err := f.signIn(f.listed, host)
	if err != nil {
		t.Fatal(err)
	}

	// Refused: it stays exactly as it was.
	const all = `SELECT md5(to_jsonb(t)::text||to_jsonb(l)::text) FROM paperboat.tunnels t JOIN paperboat.tunnel_leases l ON l.tunnel_id=t.id WHERE t.id=$1`
	before := f.text(all, id)
	taken, _, _ := f.tunnel("taken", "private")
	team := "team_last_" + f.suffix
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.owner)
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'tunnel',$2,$3,true,1)`, team, id, f.owner)
	if err := f.makeLasting(f.owner, id, taken, "name"); !errors.Is(err, tunnelv1.ErrNameConflict) {
		t.Fatalf("a name in use: %v", err)
	}
	if err := f.makeLasting(f.other, id, "", "other"); !errors.Is(err, tunnelv1.ErrNotFound) {
		t.Fatalf("another account: %v", err)
	}
	// A team's API token sees the Personal tunnel shared with the team; the lasting tunnel would be made in Personal.
	if err := f.makeLastingIn(workspace.WithPin(f.ctx, workspace.Scope{ID: team, TeamID: team}), f.owner, id, "", "pinned"); !errors.Is(err, tunnelv1.ErrNotFound) {
		t.Fatalf("a team's token: %v", err)
	}
	f.want("refused tunnel", before, all, id)

	f.exec(`UPDATE paperboat.tunnel_leases SET lease_deadline=now()+interval '1 minute' WHERE tunnel_id=$1`, id)
	for range 2 { // the second time is the same request again
		if err := f.makeLasting(f.owner, id, "", "permanent"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.makeLasting(f.owner, id, "", "second"); !errors.Is(err, tunnelv1.ErrTemporaryEnded) {
		t.Fatalf("made permanent twice: %v", err)
	}
	f.want("tunnel", label+" https://"+host+" private active <nil>", `SELECT name||' '||stable_endpoint||' '||access_mode||' '||desired_state||' '||coalesce(expires_at::text,'<nil>') FROM paperboat.tunnels WHERE id=$1`, id)
	f.want("its one route", "1 http 127.0.0.1:3000 false app.test", `SELECT count(*) OVER ()||' '||origin_scheme||' '||origin_address||' '||preserve_host||' '||host_override FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, id)
	f.want("people", "specific_emails 1", `SELECT audience||' '||generation FROM paperboat.browser_viewer_policies WHERE resource_kind='tunnel' AND resource_id=$1 AND route_id=$2`, id, route)
	f.want("IP rules", "{192.0.2.0/24}", `SELECT allow_cidrs::text FROM paperboat.access_ip_rules WHERE resource_kind='tunnel' AND resource_id=$1`, id)
	f.want("domain", domain+" ready reference", `SELECT id||' '||certificate_state||' '||certificate_reference FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND deleted_at IS NULL`, id)
	f.want("listed as a lasting tunnel", id, `SELECT paperboat.listed_tunnel_ids($1,false,NULL,$2,'','lasting','','',NULL,NULL,1)`, f.owner, id)
	// Made permanent just before its limit, its lease does not end with the old limit.
	f.want("lease", "true", `SELECT lease_deadline>now()+interval '4 minutes' FROM paperboat.tunnel_leases WHERE tunnel_id=$1`, id)

	open := func(id, route string) error {
		_, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: guest, Host: host, ResourceKind: "tunnel", ResourceID: id, RouteID: route})
		return err
	}
	for _, name := range []string{id, route} {
		if err := open(id, name); err != nil {
			t.Errorf("the signed-in guest on route %s: %v", name, err)
		}
	}
	if other, otherRoute, _ := f.tunnel("other", "private"); open(other, otherRoute) == nil {
		t.Error("the guest's sign-in opened another tunnel")
	}

	// The temporary route ends only after every edge serves the lasting one, and then the streams' time.
	service := f.tunnels()
	settle := func() {
		t.Helper()
		if err := service.SettleLasting(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	f.want("before the edge serves the lasting route", "both active", leaseState, id)
	f.want("edges given the lasting route", "1", `SELECT count(*) FROM paperboat.endpoint_edge_assignments WHERE route_id=$1 AND desired='active'`, route)
	f.exec(`UPDATE paperboat.endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE route_id=$1`, route)
	settle()
	f.want("once the edge serves the lasting route", "draining active", leaseState, id)
	f.exec(`UPDATE paperboat.tunnel_leases SET serves_until=now()-interval '1 second' WHERE tunnel_id=$1`, id)
	settle()
	f.want("after the streams' time", "none removed", leaseState, id)
	f.want("the domain after the temporary route", domain+" ready", `SELECT id||' '||certificate_state FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND deleted_at IS NULL`, id)
	if err := open(id, route); err != nil {
		t.Errorf("the signed-in guest after the temporary route ended: %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.other: false})
}

// The temporary route of a tunnel just made lasting has the settings it started with, so any change to the tunnel ends it at
// once. Its people are read from the same rows by both routes: whoever is taken off loses both.
func TestTunnelChangeEndsItsTemporaryRoutePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	for name, change := range map[string]string{
		"access":     `UPDATE paperboat.tunnels SET access_mode='team' WHERE id=$1`,
		"time limit": `UPDATE paperboat.tunnels SET expires_at=now()+interval '1 hour' WHERE id=$1`,
		"pause":      `UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`,
		"settings":   `UPDATE paperboat.tunnels SET generation=generation+1 WHERE id=$1`,
		"people":     "",
	} {
		id, host := f.leased(strings.ReplaceAll(name, " ", ""), "private", "")
		route := leasedRoute(id)
		if _, err := f.set("tunnel", id, route, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
			t.Fatal(err)
		}
		guest, err := f.signIn(f.listed, host)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.makeLasting(f.owner, id, "", name+f.suffix); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.want(name+": before the change", "both active", leaseState, id)
		if change != "" {
			f.exec(change, id)
			f.want(name+": after the change", "none removed", leaseState, id)
		} else if _, err := f.set("tunnel", id, route, AudienceSpecificEmails, 1, "someone-else@partner.test"); err != nil {
			t.Fatal(err)
		}
		if name != "people" && name != "access" {
			continue
		}
		for _, r := range []string{id, route} {
			if _, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: guest, Host: host, ResourceKind: "tunnel", ResourceID: id, RouteID: r}); err == nil {
				t.Errorf("%s: the earlier sign-in still opens route %s", name, r)
			}
		}
	}
}

// The first list of people starts at the generation the sign-ins from before it carry, and still ends them.
func TestFirstPolicyEndsEarlierSignInsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.leased("first", "private", "")
	token, err := f.signIn(f.owner, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.makeLasting(f.owner, id, "", "first"+f.suffix); err != nil {
		t.Fatal(err)
	}
	open := func() error {
		_, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: id, RouteID: leasedRoute(id)})
		return err
	}
	if err := open(); err != nil {
		t.Fatalf("the owner's sign-in on the lasting tunnel: %v", err)
	}
	if _, err := f.set("tunnel", id, leasedRoute(id), AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	if open() == nil {
		t.Error("the sign-in from before the tunnel's first list still opens it")
	}
}

// What only exists while its command runs is refused with its own reason.
func TestMakeLastingRefusesOtherTargetsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	for scheme, address := range map[string]string{"file": "0123456789abcdef", "unix": "/run/app.sock"} {
		id, _ := f.leased(scheme, "private", "")
		f.exec(`UPDATE paperboat.tunnel_routes SET origin_scheme=$2,origin_address=$3 WHERE tunnel_id=$1`, id, scheme, address)
		err := f.makeLasting(f.owner, id, "", scheme+f.suffix)
		if scheme == "file" {
			if !errors.Is(err, tunnelv1.ErrCannotLast) {
				t.Errorf("file: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("unix: %v", err)
		}
		f.want("unix origin", "unix /run/app.sock", `SELECT origin_scheme||' '||origin_address FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, id)
	}
	lapsed, _ := f.leased("lapsed", "private", "")
	f.exec(`UPDATE paperboat.tunnel_leases SET lease_deadline=now() WHERE tunnel_id=$1`, lapsed)
	if err := f.makeLasting(f.owner, lapsed, "", "lapsed"+f.suffix); !errors.Is(err, tunnelv1.ErrTemporaryEnded) {
		t.Errorf("ran out: %v", err)
	}
}
