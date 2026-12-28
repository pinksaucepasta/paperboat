package browseraccess

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// hostname gives the tunnel one more hostname, with its own route.
func (f *privatePolicyFixture) hostname(tunnel, name string) (route, host string) {
	f.t.Helper()
	route, host = "rte_"+name+"_"+f.suffix, name+"-"+f.suffix+".example.test"
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,$3,'http','exact',$4,'/',100,'http','127.0.0.1:3500','active',1,$5,$5)`, route, tunnel, name, host, f.owner)
	f.exec(`INSERT INTO paperboat.workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+name+f.suffix, f.owner, host)
	f.exec(`INSERT INTO paperboat.tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,certificate_reference,certificate_expires_at,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$3,$4,$5,'exact','dns:test','edge.example.test','managed','ready','reference',now()+interval '60 days','ready','clear',$6)`, "domain_"+name+f.suffix, f.owner, tunnel, route, host, "wsd_"+name+f.suffix)
	return route, host
}

// choose says who can open the tunnel, as the console and pb do.
func (f *privatePolicyFixture) choose(actor, tunnel, mode, key string) error {
	f.t.Helper()
	var generation int64
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT generation FROM paperboat.tunnels WHERE id=$1`, tunnel).Scan(&generation); err != nil {
		f.t.Fatal(err)
	}
	_, err := f.tunnels().PatchTunnel(f.ctx, tunnelapi.RequestContext{
		Actor:     tunnelapi.Actor{AccountID: actor, ActorID: actor, Role: "user", Scopes: []string{"tunnels:write"}},
		RequestID: "request_" + key + f.suffix, CorrelationID: "correlation_" + key + f.suffix,
	}, tunnel, tunnelv1.PatchTunnelRequest{AccessMode: &mode, MutationInput: tunnelv1.MutationInput{IdempotencyKey: key + f.suffix, RequestHash: sha256.Sum256([]byte(key)), ExpectedGeneration: generation}})
	return err
}

// User decision 2026-12-24: people are chosen for a tunnel, never for a hostname. One save lets the same people in on every
// hostname and path, also one added later, and whoever is taken off is out on all of them at once.
func TestOneListOpensEveryHostnameOfATunnelPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, first, firstHost := f.tunnel("hosts", "private")
	second, secondHost := f.hostname(id, "status")
	api := "rte_api_" + f.suffix
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'api','http','managed',$3,'/api',100,'http','127.0.0.1:3600','active',1,$4,$4)`, api, id, firstHost, f.owner)
	f.admits(firstHost, map[string]bool{f.owner: true, f.listed: false})
	f.admits(secondHost, map[string]bool{f.owner: true, f.listed: false})

	if policy, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil || policy.Generation != 1 {
		t.Fatalf("one save = %#v, %v", policy, err)
	}
	third, thirdHost := f.hostname(id, "later")
	if n := f.policies(id); n != 1 {
		t.Fatalf("the tunnel has %d lists", n)
	}
	type visit struct{ route, host, path string }
	visits := []visit{{first, firstHost, "/"}, {second, secondHost, "/"}, {third, thirdHost, "/"}, {api, firstHost, "/api/x"}}
	// open signs the guest in everywhere and returns what tells whether those sign-ins still open the tunnel.
	open := func() func() []error {
		t.Helper()
		tokens := make([]string, len(visits))
		for i, v := range visits {
			svc, err := NewService(f.store, "https://login.example.test")
			if err != nil {
				t.Fatal(err)
			}
			svc.now = f.svc.now
			if tokens[i], err = issueBrowserTokenResult(svc, f.ctx, f.listed, "ses_"+f.listed, v.host, v.path, f.now); err != nil {
				t.Fatalf("the listed person at %s%s: %v", v.host, v.path, err)
			}
		}
		return func() []error {
			answers := make([]error, len(visits))
			for i, v := range visits {
				_, answers[i] = f.svc.Authorize(f.ctx, AuthorizeRequest{Token: tokens[i], Host: v.host, ResourceKind: "tunnel", ResourceID: id, RouteID: v.route})
			}
			return answers
		}
	}
	out := func(what string, answers []error) {
		t.Helper()
		for i, err := range answers {
			if !errors.Is(err, ErrNotAuthorized) {
				t.Errorf("%s still opens %s%s: %v", what, visits[i].host, visits[i].path, err)
			}
		}
		for _, v := range visits {
			f.admits(v.host, map[string]bool{f.owner: true, f.listed: false, f.other: false})
		}
	}
	check := open()
	for i, err := range check() {
		if err != nil {
			t.Fatalf("the listed person at %s%s: %v", visits[i].host, visits[i].path, err)
		}
	}
	for _, v := range visits {
		f.admits(v.host, map[string]bool{f.other: false})
	}

	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 1, "*@company.test"); err != nil {
		t.Fatal(err)
	}
	out("someone taken off the list", check())
	f.admits(secondHost, map[string]bool{f.domain: true})

	// "Only me" is the access mode the tunnel has already: it ends the list all the same, and an open page cannot save the
	// list it read before over it.
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 2, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	check = open()
	if err := f.choose(f.other, id, "private", "stranger"); !errors.Is(err, tunnelv1.ErrNotFound) {
		t.Fatalf("a stranger ended the list: %v", err)
	}
	if err := check()[0]; err != nil {
		t.Fatalf("a refused change signed the guest out: %v", err)
	}
	if err := f.choose(f.owner, id, "private", "only-me"); err != nil {
		t.Fatal(err)
	}
	out("the list before Only me", check())
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 3, "guest@partner.test"); !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("a list read before Only me = %v, want ErrPolicyConflict", err)
	}
	f.want("the list", "owner 4 {}", `SELECT audience||' '||generation||' '||allowed_emails::text FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id)
	f.want("its change", "1 true", `SELECT count(*) OVER ()||' '||(metadata->>'list_ended') FROM paperboat.audit_events WHERE resource_id=$1 AND event_type='tunnel.access_changed' AND metadata->>'list_ended' IS NOT NULL`, id)
	if err := f.choose(f.owner, id, "private", "again"); err != nil {
		t.Fatal(err)
	}
	f.want("Only me twice", "4", `SELECT generation::text FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id)
}

// A managed route for another hostname is no route of the tunnel's own address, where it would tie with the one that is.
func TestManagedRoutesServeOnlyTheirOwnHostnamePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, _, host := f.tunnel("managed", "private")
	other := "managed-" + f.suffix + ".tunnels.example.test"
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'other','http','managed',$3,'/',100,'http','127.0.0.1:3500','active',1,$4,$4)`, "rte_other_"+f.suffix, id, other, f.owner)
	f.admits(host, map[string]bool{f.owner: true, f.listed: false})
}

// A stored path prefix is read as the edge reads it: "/api/" is "/api", and none is "/".
func TestSignInReadsPathPrefixesAsTheEdgePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, _, host := f.tunnel("prefix", "private")
	api, whole := "rte_slash_"+f.suffix, "rte_whole_"+f.suffix
	for route, at := range map[string]struct {
		prefix   any
		priority int
	}{api: {"/api/", 100}, whole: {nil, 50}} { // the lower priority number goes first
		f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,$1,'http','managed',$3,$4,$5,'http','127.0.0.1:3500','active',1,$6,$6)`, route, id, host, at.prefix, at.priority, f.owner)
	}
	for path, want := range map[string]string{"/api": api, "/api/x": api, "/apix": whole, "/": whole} {
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			got, err := resolveTunnelRequest(ctx, tx, host, path, f.now)
			if err != nil || got.route != want {
				t.Errorf("%s goes to %q, %v; want %q", path, got.route, err, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A public link limited to people opens to anyone again, on every hostname, by choosing public; a route that serves no
// website never follows the list.
func TestChoosingPublicEndsTheListOfEveryHostnamePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, first, firstHost := f.tunnel("open", "public")
	second, secondHost := f.hostname(id, "docs")
	tcp := "rte_tcp_" + f.suffix
	f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,preserve_host,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'db','private_tcp','catch_all','tcp','127.0.0.1:5432',false,'active',1,$3,$3)`, tcp, id, f.owner)
	limited := func() (out string) {
		t.Helper()
		for _, route := range []string{first, second, tcp} {
			out += f.text(`SELECT paperboat.public_link_limited('tunnel',$1,$2,$3,NULL)::text`, id, route, f.owner) + " "
		}
		return out
	}
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	if got := limited(); got != "true true false " {
		t.Fatalf("limited routes = %q", got)
	}
	f.want("a TCP route's own authority", "1", `SELECT count(*)::text FROM paperboat.current_tunnel_route_viewer_policy v JOIN paperboat.tunnels t ON t.id=$1 WHERE v.route_id=$2 AND v.effective_access_mode='public' AND v.viewer_policy_generation=t.access_generation`, id, tcp)
	for _, host := range []string{firstHost, secondHost} {
		f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.other: false})
	}
	if err := f.choose(f.owner, id, "public", "anyone"); err != nil {
		t.Fatal(err)
	}
	if got := limited(); got != "false false false " {
		t.Fatalf("limited routes after public = %q", got)
	}
	for _, host := range []string{firstHost, secondHost} {
		f.takesNoSignIn(host, ErrNotAuthorized)
	}
}

// A private tunnel says whom it lets in: only its owner, or, where a team governs it and no list was ever saved, also
// whoever an access rule of the team allows. What the view says is what a sign-in gets.
func TestPrivateTunnelSaysWhomItLetsInPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	repository, err := tunnelv1.NewRepository(f.store, "targets.example.test")
	if err != nil {
		t.Fatal(err)
	}
	says := func(what, id string, rules bool, listed int) {
		t.Helper()
		facts, err := repository.ViewFacts(f.ctx, []string{f.owner}, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		n, ok := facts.AllowedViewers[id]
		if !ok {
			n = -1
		}
		if facts.AccessRules[id] != rules || n != listed {
			t.Errorf("%s: access rules %v, %d listed; want %v, %d", what, facts.AccessRules[id], n, rules, listed)
		}
	}
	team := f.paidTeam("says", f.domain, f.other)
	own, _, ownHost := f.tunnel("own", "private")
	f.bind(team, "tunnel", own, f.domain)
	says("a personal tunnel", own, false, -1)
	f.admits(ownHost, map[string]bool{f.owner: true, f.domain: false})

	id, route, host := f.tunnelOwned("teams", "private", team)
	f.bind(team, "tunnel", id, f.domain)
	says("a team's tunnel without a list", id, true, -1)
	f.admits(host, map[string]bool{f.domain: true, f.other: false, f.listed: false})
	if _, err := f.set("tunnel", id, AudienceSpecificEmails, 0, "*@company.test"); err != nil {
		t.Fatal(err)
	}
	says("a team's tunnel with a list", id, false, 1)
	if _, err := f.set("tunnel", id, AudienceOwner, 1); err != nil {
		t.Fatal(err)
	}
	says("a team's tunnel whose list ended", id, false, 0)
	f.admits(host, map[string]bool{f.owner: true, f.domain: false, f.other: false})

	f.exec(`DELETE FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id)
	f.exec(`UPDATE paperboat.tunnels SET access_mode='team' WHERE id=$1`, id)
	says("a tunnel open to the team", id, false, -1)
	f.exec(`UPDATE paperboat.tunnels SET access_mode='private' WHERE id=$1`, id)
	f.exec(`UPDATE paperboat.tunnel_routes SET desired_state='disabled' WHERE id=$1`, route)
	says("a tunnel without a web route", id, false, -1)

	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, team)
	defer f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	says("a tunnel of a team's machine", own, true, -1)
	f.admits(ownHost, map[string]bool{f.domain: true, f.other: false})
	f.exec(`UPDATE paperboat.user_machines SET revoked_at=now() WHERE id=$1`, f.machine)
	says("a tunnel of a removed machine", own, false, -1)
	f.exec(`UPDATE paperboat.user_machines SET revoked_at=NULL WHERE id=$1`, f.machine)

	// A list of a team, from when it was public, lets nobody in while it is private.
	f.exec(`INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,team_id,generation,updated_by_account) VALUES('tunnel',$1,$2,'team',$3,1,$2)`, own, f.owner, team)
	says("a private tunnel with a team's list", own, false, 0)
	f.exec(`DELETE FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, own) // it names the team, which goes first
}

// User decision 2026-12-24: on a team's machine whoever may manage its tunnels changes who can open one, its people and its
// access keys; having made the tunnel is no right there. On a personal machine they stay its maker's.
func TestWhoManagesATeamsMachineChangesWhoCanOpenItsTunnelsPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	manager, member, outsider, admin := f.domain, f.listed, f.other, f.subdomain
	team, rival := f.paidTeam("manages", manager, member, admin), f.paidTeam("rival", outsider)
	// The maker is an ordinary member: the team is somebody else's.
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, team, admin)
	f.exec(`UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['tunnel_host'] WHERE id=$1`, f.machine)
	f.bind(team, "machine", f.machine)
	f.bind(rival, "machine", f.machine)
	teamstest.SetMachineAccess(t, f.store, team, f.machine, manager, "tunnel_manage")
	teamstest.SetMachineAccess(t, f.store, rival, f.machine, outsider, "tunnel_manage")
	id, route, host := f.tunnelOwned("manages", "private", team)
	f.bind(team, "tunnel", id, f.owner, manager, member, admin)

	people := func(ctx context.Context, actor string) error {
		t.Helper()
		var generation int64
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(max(generation),0) FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		_, err := f.svc.SetViewerPolicy(ctx, SetViewerPolicyRequest{ActorAccountID: actor, ResourceKind: "tunnel", ResourceID: id, Audience: AudienceSpecificEmails, AllowedEmails: []string{"*@company.test"}, ExpectedGeneration: generation})
		return err
	}
	keys := 0
	may := func(who, actor string, want bool) {
		t.Helper()
		keys++
		_, reads := f.svc.GetViewerPolicy(f.ctx, actor, "tunnel", id)
		_, makes := f.svc.CreateAccessKey(f.ctx, actor, "tunnel", id, fmt.Sprint("key ", keys))
		for what, err := range map[string]error{"reading the list": reads, "changing the list": people(f.ctx, actor), "making a key": makes} {
			if want && err != nil || !want && !errors.Is(err, ErrNotAuthorized) {
				t.Errorf("%s, %s: %v, want allowed %v", who, what, err, want)
			}
		}
	}
	may("the maker on their own machine", f.owner, true)
	may("who manages tunnels on another's personal machine", manager, false)

	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, team)
	defer f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	may("a manager who did not make it", manager, true)
	may("the maker without the right", f.owner, false)
	may("a member without the right", member, false)
	may("another team's manager", outsider, false)
	may("the team's owner, whom its policy gives nothing", admin, true)

	token := auth.WithAPIToken(f.ctx, "tok")
	for _, actor := range []string{manager, admin} {
		if err := people(token, actor); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("%s changes the list through an API token: %v", actor, err)
		}
	}
	// A token of the team's owner still reads and deletes keys; making one is a change.
	if _, err := f.svc.ListAccessKeys(token, admin, "tunnel", id); err != nil {
		t.Errorf("the owner's token reads the keys: %v", err)
	}
	if _, err := f.svc.CreateAccessKey(token, admin, "tunnel", id, "a token's"); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("the owner's token makes a key: %v", err)
	}

	key := f.key(manager, "tunnel", id, "the manager's")
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); err != nil {
		t.Fatalf("a manager's key: %v", err)
	}
	teamstest.SetMachineAccess(t, f.store, team, f.machine, manager)
	may("who no longer manages it", manager, false)
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("a key outlived its maker's right: %v", err)
	}
}

// Who may change a tunnel's people only as a team's admin needs that team's SSO sign-in, as for its other settings. The key
// they made keeps working meanwhile: a script has nobody to sign in.
func TestATeamsAdminNeedsItsSSOSignInForWhoCanOpenPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	admin := f.subdomain
	team := f.paidTeam("ssodue", admin)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, team, admin)
	id, route, host := f.tunnel("ssodue", "private")
	f.bind(team, "tunnel", id, admin)
	key := f.key(admin, "tunnel", id, "the admin's")
	public, _, _ := f.tunnel("ssoshared", "public")
	f.bind(team, "tunnel", public)

	calls := func(actor string) map[string]error {
		_, reads := f.svc.GetViewerPolicy(f.ctx, actor, "tunnel", id)
		_, changes := f.svc.SetViewerPolicy(f.ctx, SetViewerPolicyRequest{ActorAccountID: actor, ResourceKind: "tunnel", ResourceID: id, Audience: AudienceOwner})
		_, lists := f.svc.ListAccessKeys(f.ctx, actor, "tunnel", id)
		_, makes := f.svc.CreateAccessKey(f.ctx, actor, "tunnel", id, "another")
		return map[string]error{"reading the list": reads, "changing the list": changes, "listing keys": lists, "making a key": makes,
			"deleting a key": f.svc.DeleteAccessKey(f.ctx, actor, "tunnel", id, key.ID)}
	}
	f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team)
	for what, err := range calls(admin) {
		if !errors.Is(err, teams.ErrSSORequired) {
			t.Errorf("%s with the SSO sign-in due: %v", what, err)
		}
	}
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); err != nil {
		t.Errorf("the admin's key with the SSO sign-in due: %v", err)
	}
	// The maker, on their own machine: their own tunnel stays theirs, opening it to the team is the team's to allow.
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, team, admin)
	if _, err := f.svc.GetViewerPolicy(f.ctx, f.owner, "tunnel", id); err != nil {
		t.Errorf("the maker reads their own list: %v", err)
	}
	share := func() error {
		_, err := f.svc.SetViewerPolicy(f.ctx, SetViewerPolicyRequest{ActorAccountID: f.owner, ResourceKind: "tunnel", ResourceID: public, Audience: AudienceTeam, TeamID: team})
		return err
	}
	if err := share(); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("the maker opens it to the team with the SSO sign-in due: %v", err)
	}
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, team, f.owner)
	if err := share(); err != nil {
		t.Errorf("the maker opens it to the team after signing in: %v", err)
	}
	for what, err := range calls(admin) { // now the team's owner, whom SSO never locks out
		if err != nil {
			t.Errorf("%s by the team's owner: %v", what, err)
		}
	}
}

// Whoever a team lets in to a tunnel needs that team's SSO sign-in, to open it and to keep it open; not who is let in by
// email, the owner of a personal tunnel, or whom the team never locks out.
func TestWhomATeamLetsInNeedsItsSSOSignInPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	member, boss := f.domain, f.subdomain
	team := f.paidTeam("ssoopen", member, boss)
	f.exec(`UPDATE paperboat.teams SET owner_account=$2,sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team, boss)
	signedIn := func(ago string) {
		t.Helper()
		f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, member, ago)
	}
	policy := func(id, audience string, emails ...string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,team_id,allowed_emails,generation,updated_by_account) VALUES('tunnel',$1,$2,$3,CASE WHEN $3='team' THEN $4 END,coalesce($5::text[],'{}'),1,$2)`, id, f.owner, audience, team, emails)
	}
	type link struct {
		id, route, host string
		maker           bool // its owner opens it without the sign-in
	}
	links := map[string]link{}
	add := func(what, name, mode, owner string, maker bool, users ...string) string {
		id, route, host := f.tunnelOwned(name, mode, owner)
		f.bind(team, "tunnel", id, users...)
		links[what] = link{id, route, host, maker}
		return id
	}
	add("the team's own tunnel", "ssoown", "private", team, false, member, boss)
	add("a tunnel shared with the team", "ssomode", "team", "", true, member, boss, f.owner)
	policy(add("a public link for my team", "ssomine", "public", "", true), AudienceTeam)
	governed := add("a list on the team's private tunnel", "ssolist", "private", team, false, member, boss)
	policy(governed, AudienceSpecificEmails, "*@company.test", "*@sub.company.test")
	defer f.exec(`DELETE FROM paperboat.browser_viewer_policies WHERE owner_account_id=$1`, f.owner) // they name the team

	for what, l := range links {
		authorize := func(token string) error {
			_, err := f.svc.Authorize(f.ctx, AuthorizeRequest{Token: token, Host: l.host, ResourceKind: "tunnel", ResourceID: l.id, RouteID: l.route})
			return err
		}
		signedIn("0")
		token, err := f.signIn(member, l.host)
		if err != nil {
			t.Errorf("%s: a member who signed in: %v", what, err)
			continue
		}
		if err := authorize(token); err != nil {
			t.Errorf("%s: kept open: %v", what, err)
		}
		signedIn("2 hours")
		if err := authorize(token); !errors.Is(err, ErrExpired) {
			t.Errorf("%s: still open after the sign-in ran out: %v, want to sign in again", what, err)
		}
		if _, err := f.signIn(member, l.host); !errors.Is(err, teams.ErrSSORequired) {
			t.Errorf("%s: opened without the sign-in: %v, want the SSO refusal", what, err)
		}
		if _, err := f.signIn(boss, l.host); err != nil {
			t.Errorf("%s: the team's owner: %v", what, err)
		}
		if _, err := f.signIn(f.owner, l.host); l.maker && err != nil {
			t.Errorf("%s: its maker: %v", what, err)
		}
	}
	if _, err := f.signIn(f.owner, links["a list on the team's private tunnel"].host); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("who made the team's tunnel, without the sign-in: %v, want the SSO refusal", err)
	}
	list, _, listed := f.tunnel("ssoemail", "public")
	policy(list, AudienceSpecificEmails, "*@company.test")
	f.admits(listed, map[string]bool{member: true, f.other: false})

	// An exempt member's opening is recorded, once.
	f.exec(`UPDATE paperboat.team_members SET sso_exempt=true WHERE team_id=$1 AND account_id=$2`, team, member)
	for range 2 {
		f.admits(links["the team's own tunnel"].host, map[string]bool{member: true})
	}
	f.want("records of an exempt member", "1", `SELECT count(*)::text FROM paperboat.audit_events WHERE resource_id=$1 AND actor_user_id=$2 AND event_type='sso.bypassed'`, team, member)
}

// The right to a tunnel's people and keys comes from a team's policy: none of these runs beside a change of one.
func TestWhoCanOpenWaitsForATeamChangePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, _, _ := f.tunnel("fence", "private")
	key := f.key(f.owner, "tunnel", id, "hook")
	calls := map[string]func(context.Context) error{
		"reading the list": func(ctx context.Context) error {
			_, err := f.svc.GetViewerPolicy(ctx, f.owner, "tunnel", id)
			return err
		},
		"listing keys": func(ctx context.Context) error {
			_, err := f.svc.ListAccessKeys(ctx, f.owner, "tunnel", id)
			return err
		},
		"making a key": func(ctx context.Context) error {
			_, err := f.svc.CreateAccessKey(ctx, f.owner, "tunnel", id, "second")
			return err
		},
		"deleting a key": func(ctx context.Context) error {
			return f.svc.DeleteAccessKey(ctx, f.owner, "tunnel", id, key.ID)
		},
	}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		for name, call := range calls {
			waits, cancel := context.WithTimeout(f.ctx, 500*time.Millisecond)
			if err := call(waits); err == nil {
				t.Errorf("%s ran during a team's change", name)
			}
			cancel()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, call := range calls {
		if err := call(f.ctx); err != nil {
			t.Errorf("%s afterwards: %v", name, err)
		}
	}
}

// Two failed renewals closed the sign-in of a customer's hostname although its certificate was valid for weeks.
func TestFailedRenewalsKeepTheSignInOfAHostnamePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, _, _ := f.tunnel("renewals", "private")
	_, host := f.hostname(id, "renewals")
	for _, state := range []string{"ready", "renewing", "failed"} {
		f.exec(`UPDATE paperboat.tunnel_domains SET certificate_state=$2 WHERE hostname=$1`, host, state)
		if _, err := f.signIn(f.owner, host); err != nil {
			t.Errorf("%s with a valid certificate: %v", state, err)
		}
	}
}
