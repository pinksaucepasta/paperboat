package browseraccess

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accessrules"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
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
		EndpointBuilder: func(string, string) (string, error) { return "", errors.New("a preview keeps its address") },
		CursorKey:       []byte(strings.Repeat("k", 32)),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return service
}

// makePermanent returns the new tunnel's id. The key names the attempt.
func (f *privatePolicyFixture) makePermanent(actor, preview, name, key string) (string, error) {
	f.t.Helper()
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnels t USING paperboat.preview_handovers h WHERE h.tunnel_id=t.id AND h.preview_id=$1`, preview)
	})
	return f.makePermanentIn(f.ctx, actor, preview, name, key)
}

func (f *privatePolicyFixture) makePermanentIn(ctx context.Context, actor, preview, name, key string) (string, error) {
	f.t.Helper()
	result, err := f.tunnels().MakePreviewPermanent(ctx, previewtunnelapi.RequestContext{
		Actor:     previewtunnelapi.Actor{AccountID: actor, ActorID: actor, Role: "user", Scopes: []string{"tunnels:write"}},
		RequestID: "request_" + key, CorrelationID: "correlation_" + key,
	}, preview, name, tunnelv1.MutationInput{IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(preview + name))})
	return result.Tunnel.ID, err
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

// A preview made permanent becomes a tunnel with the same address, people, IP rules and domain, and nobody is signed
// out: the preview serves until the edges serve the tunnel, and a sign-in for it is good on both.
func TestMakePreviewPermanentPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.previewAt("perm", "private", "", "foreground", "")
	label, _, _ := strings.Cut(host, ".")
	domain, name := "domain_"+f.suffix, "app-"+f.suffix+".example.test"
	f.exec(`UPDATE paperboat.preview_leases SET user_deadline=now()+interval '30 minutes',host_header='app.test' WHERE id=$1`, id)
	f.exec(`UPDATE paperboat.runtime_carrier_attachments SET agent_capabilities=ARRAY['endpoints','tunnel_endpoints'] WHERE machine_id=$1`, f.machine)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET tunnel_endpoints_epoch=process_epoch,region='test',failure_domain='test',roles=ARRAY['edge'],transports=ARRAY['http3','http2'],capacity_observed_at=now(),registry_expires_at=now()+interval '1 hour' WHERE id=(SELECT edge_node_id FROM paperboat.endpoint_edge_assignments WHERE route_id=$1)`, id)
	f.exec(`INSERT INTO paperboat.access_ip_rules(resource_kind,resource_id,allow_cidrs,updated_by) VALUES('preview',$1,ARRAY['192.0.2.0/24'],$2)`, id, f.owner)
	f.exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+f.suffix, f.owner, name)
	f.exec(`INSERT INTO paperboat.preview_domains(id,account_id,preview_id,preview_generation,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,certificate_reference,certificate_expires_at,caa_state,conflict_state,workspace_domain_id)
SELECT $1,$2,id,generation,$4,'exact','dns-preview-platform','edge.example.test','managed','ready','reference',now()+interval '60 days','ready','clear',$5 FROM paperboat.preview_leases WHERE id=$3`, domain, f.owner, id, name, "wsd_"+f.suffix)
	f.exec(`INSERT INTO paperboat.tunnel_certificate_records(id,domain_id,account_id,user_account_id,hostname,domain_generation,certificate_generation,strategy,state,certificate_reference,master_key_reference,certificate_ciphertext,private_key_ciphertext,fingerprint,issuer,not_before,expires_at,renewal_at,target_kind,preview_id,preview_generation,preview_state,preview_expires_at)
SELECT 'certificate_'||$1,$1,$2,$2,$4,1,4,'delegated_dns01','active','reference','key',decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),decode(repeat('03',32),'hex'),'test-ca',now()-interval '1 day',now()+interval '60 days',now()+interval '30 days','preview_lease',id,generation,'active',lease_deadline FROM paperboat.preview_leases WHERE id=$3`, domain, f.owner, id, name)
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnel_certificate_records WHERE domain_id=$1`, domain)
	})
	if _, err := f.set("preview", id, id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	guest, err := f.signIn(f.listed, host)
	if err != nil {
		t.Fatal(err)
	}

	// Refused: the preview stays exactly as it was.
	before := f.text(`SELECT md5(to_jsonb(p)::text) FROM paperboat.preview_leases p WHERE id=$1`, id)
	taken, _, _ := f.tunnel("taken", "private")
	limits := config.Default().Billing.Limits
	limits.Publications = config.PlanLimit{Free: 1, Pro: 1, TeamCeiling: 1}
	planlimits.Configure(limits, "")
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	if _, err := f.makePermanent(f.owner, id, "", "limit"); !errors.Is(err, planlimits.ErrLimitReached) {
		t.Fatalf("over the plan limit: %v", err)
	}
	team := "team_perm_" + f.suffix
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.owner)
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'preview',$2,$4,true,1),($1,'tunnel',$3,$4,true,1)`, team, id, taken, f.owner)
	limits.Publications = config.PlanLimit{Free: 2, Pro: 2, TeamCeiling: 2} // full, the team too: the preview's own place passes on
	planlimits.Configure(limits, "")
	if _, err := f.makePermanent(f.owner, id, taken, "name"); !errors.Is(err, tunnelv1.ErrNameConflict) {
		t.Fatalf("a name in use: %v", err)
	}
	if _, err := f.makePermanent(f.other, id, "", "other"); !errors.Is(err, tunnelv1.ErrPreviewNotFound) {
		t.Fatalf("another account: %v", err)
	}
	// A team's API token sees the Personal preview shared with the team; the tunnel would be made in Personal.
	if _, err := f.makePermanentIn(workspace.WithPin(f.ctx, workspace.Scope{ID: team, TeamID: team}), f.owner, id, "", "pinned"); !errors.Is(err, tunnelv1.ErrPreviewNotFound) {
		t.Fatalf("a team's token: %v", err)
	}
	f.want("refused preview", before, `SELECT md5(to_jsonb(p)::text) FROM paperboat.preview_leases p WHERE id=$1`, id)
	f.want("refused preview's address", "0", `SELECT count(*) FROM paperboat.preview_handovers WHERE preview_id=$1`, id)

	f.exec(`UPDATE paperboat.preview_leases SET lease_deadline=now()+interval '1 minute' WHERE id=$1`, id)
	tunnel, err := f.makePermanent(f.owner, id, "", "permanent")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.makePermanent(f.owner, id, "", "permanent"); err != nil || again != tunnel {
		t.Fatalf("the same request again = %q, %v; want %q", again, err, tunnel)
	}
	if _, err := f.makePermanent(f.owner, id, "", "second"); !errors.Is(err, tunnelv1.ErrPreviewEnded) {
		t.Fatalf("made permanent twice: %v", err)
	}
	route := f.text(`SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
	f.want("tunnel", label+" https://"+host+" private active <nil>", `SELECT name||' '||stable_endpoint||' '||access_mode||' '||desired_state||' '||coalesce(expires_at::text,'<nil>') FROM paperboat.tunnels WHERE id=$1`, tunnel)
	f.want("route", "http 127.0.0.1:3000 false app.test", `SELECT origin_scheme||' '||origin_address||' '||preserve_host||' '||host_override FROM paperboat.tunnel_routes WHERE id=$1`, route)
	f.want("address owner", "tunnel "+tunnel, `SELECT resource_kind||' '||resource_id FROM paperboat.managed_hostnames WHERE hostname=$1`, host)
	f.want("team share", team, `SELECT team_id FROM paperboat.team_resource_bindings WHERE resource_kind='tunnel' AND resource_id=$1 AND active`, tunnel)
	f.want("people", "specific_emails {guest@partner.test}", `SELECT audience||' '||allowed_emails::text FROM paperboat.browser_viewer_policies WHERE resource_kind='tunnel' AND resource_id=$1 AND route_id=$2`, tunnel, route)
	f.want("IP rules", "{192.0.2.0/24}", `SELECT allow_cidrs::text FROM paperboat.access_ip_rules WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel)
	f.want("domain", domain+" ready", `SELECT id||' '||certificate_state FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND hostname=$2 AND deleted_at IS NULL`, tunnel, name)
	f.want("certificates", "4 preview_lease superseded,5 durable_route active", `SELECT string_agg(certificate_generation||' '||target_kind||' '||state,',' ORDER BY certificate_generation) FROM paperboat.tunnel_certificate_records WHERE domain_id=$1`, domain)
	// Made permanent just before its limit, it does not end with the old limit.
	f.want("preview", "active true true", `SELECT terminal_state||' '||(user_deadline IS NULL)||' '||(lease_deadline>now()+interval '4 minutes') FROM paperboat.preview_leases WHERE id=$1`, id)
	f.want("previews listed", "0", `SELECT count(*) FROM paperboat.manageable_preview_ids($1,false,NULL,'','','','',NULL,NULL,100) AS listed WHERE listed=$2`, f.owner, id)

	open := func(kind, id, route string) error {
		_, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: guest, Host: host, ResourceKind: kind, ResourceID: id, RouteID: route})
		return err
	}
	if err := open("preview", id, id); err != nil {
		t.Errorf("the signed-in guest on the preview: %v", err)
	}
	if err := open("tunnel", tunnel, route); err != nil {
		t.Errorf("the signed-in guest on the tunnel: %v", err)
	}
	if other, otherRoute, _ := f.tunnel("other", "private"); open("tunnel", other, otherRoute) == nil {
		t.Error("the guest's sign-in opened another tunnel")
	}

	// The preview ends only after every edge serves the tunnel, and then the streams' time.
	service := f.tunnels()
	settle := func() {
		t.Helper()
		if err := service.SettlePreviewHandovers(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	f.want("handover before the edge serves the tunnel", "active true", `SELECT p.terminal_state||' '||(h.ends_at IS NULL) FROM paperboat.preview_leases p JOIN paperboat.preview_handovers h ON h.preview_id=p.id WHERE p.id=$1`, id)
	f.want("edges given the tunnel", "1", `SELECT count(*) FROM paperboat.endpoint_edge_assignments WHERE route_id=$1 AND desired='active'`, route)
	f.exec(`UPDATE paperboat.endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE route_id=$1`, route)
	settle()
	f.want("handover once the edge serves the tunnel", "active false", `SELECT p.terminal_state||' '||(h.ends_at IS NULL) FROM paperboat.preview_leases p JOIN paperboat.preview_handovers h ON h.preview_id=p.id WHERE p.id=$1`, id)
	f.exec(`UPDATE paperboat.preview_handovers SET ends_at=now()-interval '1 second' WHERE preview_id=$1`, id)
	settle()
	f.want("preview after the streams' time", "stopped", `SELECT terminal_state FROM paperboat.preview_leases WHERE id=$1`, id)
	f.want("the preview's copy of the domain", "0", `SELECT count(*) FROM paperboat.preview_domains WHERE preview_id=$1`, id)
	if err := open("tunnel", tunnel, route); err != nil {
		t.Errorf("the signed-in guest after the preview ended: %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.other: false})
}

// Whoever loses access to the tunnel loses it at once: the preview still serving next to it ends with the change, and an
// earlier sign-in is not carried over.
func TestTunnelChangeEndsThePreviewItCameFromPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	team := "team_perm_" + f.suffix
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.owner)
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	for name, change := range map[string]func(tunnel, route string){
		"people": func(tunnel, route string) {
			if _, err := f.set("tunnel", tunnel, route, AudienceSpecificEmails, 1, "someone-else@partner.test"); err != nil {
				t.Fatal(err)
			}
		},
		"access": func(tunnel, _ string) { f.exec(`UPDATE paperboat.tunnels SET access_mode='team' WHERE id=$1`, tunnel) },
		"time limit": func(tunnel, _ string) {
			f.exec(`UPDATE paperboat.tunnels SET expires_at=now()+interval '1 hour' WHERE id=$1`, tunnel)
		},
		"pause": func(tunnel, _ string) {
			f.exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)
		},
		"IP rules": func(tunnel, _ string) {
			f.exec(`INSERT INTO paperboat.access_ip_rules(resource_kind,resource_id,deny_cidrs,updated_by) VALUES('tunnel',$1,ARRAY['192.0.2.0/24'],$2)`, tunnel, f.owner)
		},
		"route": func(_, route string) {
			f.exec(`UPDATE paperboat.tunnel_routes SET generation=generation+1 WHERE id=$1`, route)
		},
		"team share": func(tunnel, _ string) {
			f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel)
		},
		"team deleted": func(tunnel, _ string) {
			f.exec(`DELETE FROM paperboat.team_resource_bindings WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel)
		},
	} {
		slug := strings.ToLower(strings.ReplaceAll(name, " ", ""))
		// One carrier per machine and edge: each case gets its own machine's fixture rows out of the way.
		id, host := f.previewAt(slug, "private", "", "foreground", "")
		if _, err := f.set("preview", id, id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
			t.Fatal(err)
		}
		guest, err := f.signIn(f.listed, host)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'preview',$2,$3,true,1)`, team, id, f.owner)
		tunnel, err := f.makePermanent(f.owner, id, "", slug+f.suffix)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		route := f.text(`SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
		f.exec(`UPDATE paperboat.tunnels SET name=name||'-renamed',generation=generation+1 WHERE id=$1`, tunnel)
		f.want(name+": preview after a rename", "active", `SELECT terminal_state FROM paperboat.preview_leases WHERE id=$1`, id)
		change(tunnel, route)
		f.want(name+": preview after the change", "stopped", `SELECT terminal_state FROM paperboat.preview_leases WHERE id=$1`, id)
		if name == "people" || name == "access" {
			if _, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: guest, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route}); err == nil {
				t.Errorf("%s: the earlier sign-in still opens the tunnel", name)
			}
		}
	}
}

// The tunnel's first own list of people starts at the generation an unlisted preview's sign-ins carry, and still ends them.
func TestFirstTunnelPolicyEndsThePreviewSignInsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, host := f.previewAt("first", "private", "", "foreground", "")
	token, err := f.signIn(f.owner, host)
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := f.makePermanent(f.owner, id, "", "first"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	route := f.text(`SELECT id FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
	open := func() error {
		_, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: tunnel, RouteID: route})
		return err
	}
	if err := open(); err != nil {
		t.Fatalf("the owner's sign-in on the tunnel: %v", err)
	}
	if _, err := f.set("tunnel", tunnel, route, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	if open() == nil {
		t.Error("the sign-in from before the tunnel's new list still opens it")
	}
}

// What has no tunnel counterpart is refused with its own reason.
func TestMakePreviewPermanentRefusesOtherTargetsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	for scheme, address := range map[string]string{"file": "file_00000000-0000-4000-8000-000000000001", "unix": "/run/app.sock"} {
		id, _ := f.previewAt(scheme, "private", "", "foreground", "")
		f.exec(`UPDATE paperboat.preview_leases SET target_scheme=$2,target_address=$3 WHERE id=$1`, id, scheme, address)
		tunnel, err := f.makePermanent(f.owner, id, "", scheme+f.suffix)
		if scheme == "file" {
			if !errors.Is(err, tunnelv1.ErrPreviewNotPermanent) {
				t.Errorf("file: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("unix: %v", err)
		}
		f.want("unix origin", "unix /run/app.sock", `SELECT origin_scheme||' '||origin_address FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
	}
	ended, _ := f.previewAt("ended", "private", "", "foreground", "")
	f.exec(`UPDATE paperboat.preview_leases SET terminal_state='stopped',stopped_at=now() WHERE id=$1`, ended)
	if _, err := f.makePermanent(f.owner, ended, "", "ended"+f.suffix); !errors.Is(err, tunnelv1.ErrPreviewEnded) {
		t.Errorf("ended: %v", err)
	}
}

// IP rules saved while the preview is being made permanent are refused, not kept on a preview nobody reads any more.
func TestIPRulesDuringMakePermanentPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, _ := f.previewAt("iprace", "private", "", "foreground", "")
	tunnel, _, _ := f.tunnel("iprace", "private")
	making, err := f.store.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer making.Rollback()
	for _, step := range []string{
		`SELECT 1 FROM paperboat.preview_leases WHERE id=$1 AND $2<>'' FOR UPDATE`,
		`INSERT INTO paperboat.preview_handovers(preview_id,tunnel_id,policy_generation) VALUES($1,$2,1)`,
		`UPDATE paperboat.preview_leases SET user_deadline=NULL WHERE id=$1 AND $2<>''`,
	} {
		if _, err := making.ExecContext(f.ctx, step, id, tunnel); err != nil {
			t.Fatal(err)
		}
	}
	saved := make(chan error, 1)
	go func() {
		_, err := accessrules.New(f.store).Put(f.ctx, f.owner, "preview", id, accessrules.Rules{Deny: []string{"192.0.2.0/24"}})
		saved <- err
	}()
	select {
	case err := <-saved:
		t.Fatalf("saved without waiting for the preview: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := making.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-saved; !errors.Is(err, accessrules.ErrNotFound) {
		t.Fatalf("saved on a preview that is a tunnel now: %v", err)
	}
	f.want("rules on the old preview", "0", `SELECT count(*) FROM paperboat.access_ip_rules WHERE resource_kind='preview' AND resource_id=$1`, id)
}
