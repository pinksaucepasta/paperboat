package selfhost

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// sharedFixture is Bob's server eu-1 in region eu, ready and reachable, and three accounts that have nothing.
type sharedFixture struct {
	*enrollFixture
	server            string
	edge, relay       string // its nodes
	bob, lisa, carol  string
	credentialOfNodes string
}

func newSharedFixture(t *testing.T) *sharedFixture {
	e := newEnrollFixture(t)
	f := &sharedFixture{enrollFixture: e, bob: e.owner, lisa: e.user("lisa"), carol: e.user("carol")}
	f.exec(`UPDATE paperboat.users SET display_name=CASE id WHEN $1 THEN 'Bob B' WHEN $2 THEN 'Lisa L' ELSE 'Carol C' END WHERE id IN ($1,$2,$3)`, f.bob, f.lisa, f.carol)
	f.region("Bobs secret lair", "eu")
	t.Cleanup(func() {
		for _, account := range []string{f.bob, f.lisa, f.carol} {
			for _, table := range []string{"selfhost_server_accounts", "selfhost_regions", "workspace_edge_sets", "workspace_edge_wakes"} {
				f.exec(`DELETE FROM paperboat.`+table+` WHERE scope_id=$1`, account)
			}
			f.exec(`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`, account)
			f.exec(`DELETE FROM paperboat.tunnels WHERE account_id=$1`, account)
			f.exec(`DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:'||$1`, account)
			f.exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, account)
			f.exec(`DELETE FROM paperboat.user_machines WHERE user_id=$1`, account)
			f.exec(`DELETE FROM paperboat.announcements WHERE audience_value=$1`, account)
		}
	})
	f.server = f.add("eu-1", "93.184.216.35")
	f.edge, f.credentialOfNodes = f.credential(f.server)
	f.relay = f.one(`SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='relay'`, f.server)
	return f
}

// add gives Bob one more server, up and reachable.
func (f *sharedFixture) add(id, ip string) string {
	f.t.Helper()
	_, token := f.token(id)
	if err := f.join(newServer(f.t, "eu"), token); err != nil {
		f.t.Fatal(err)
	}
	server := f.one(`SELECT server_id FROM paperboat.selfhost_servers WHERE scope_id=$1 AND slug=$2`, f.bob, id)
	f.serves(server, ip)
	return server
}

// serves makes the nodes of server healthy.
func (f *sharedFixture) serves(server, ip string) {
	f.t.Helper()
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now()+interval '10 minutes',registry_expires_at=now()+interval '1 hour',public_ingress_ipv4=$2::inet,public_ingress_verified_at=now()
 WHERE id IN (SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1)`, server, ip)
}

func (f *sharedFixture) one(query string, args ...any) (out string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(f.t.Context(), query, args...).Scan(&out); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
	return out
}

func (f *sharedFixture) code() string {
	f.t.Helper()
	made, err := f.service.CreateShareCode(f.t.Context(), f.bob, f.server)
	if err != nil {
		f.t.Fatal(err)
	}
	return made.Code
}

func (f *sharedFixture) share(account string) SharedServer {
	f.t.Helper()
	out, err := f.service.AddSharedServer(f.t.Context(), account, Scope{}, f.code())
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *sharedFixture) useOwnRegion(account string) {
	f.t.Helper()
	if _, err := f.service.SetEdgePair(f.t.Context(), account, Scope{}, "self_hosted", "eu", ""); err != nil {
		f.t.Fatalf("%s goes to region eu: %v", account, err)
	}
}

func (f *sharedFixture) mayUse(account, capability string) bool {
	f.t.Helper()
	node := f.edge
	if capability == "relay" {
		node = f.relay
	}
	return f.one(`SELECT paperboat.node_pool_eligible($1,$2,$3)::text`, node, account, capability) == "true"
}

func (f *sharedFixture) runs() ServerRun {
	f.t.Helper()
	check, err := f.service.UpdateCheck(f.t.Context(), f.credentialOfNodes, nil)
	if err != nil || check.Run == nil {
		f.t.Fatalf("check-in: %+v %v", check, err)
	}
	return ServerRun{Tunnels: check.Run.Tunnels, Relay: check.Run.Relay}
}

// tunnel gives account a tunnel with a public TCP port, and returns why it was refused.
func (f *sharedFixture) tunnel(account, name string, port int) error {
	f.t.Helper()
	machine, id := testutil.PublicationMachine(f.t, f.store.SQL(), account), "tun_"+name+"_"+f.stamp
	f.exec(`INSERT INTO paperboat.tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,desired_state)
 VALUES($1,$2,$3,'endpoint_'||gen_random_uuid(),'https://'||replace($1,'_','-')||'.example.test',$4,$2,'active')`, id, account, name, machine)
	_, err := f.store.SQL().ExecContext(f.t.Context(), `INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('rte_'||$1,$1,'default','tcp','managed',replace($1,'_','-')||'.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, id, account, port)
	return err
}

func TestAShareCodeWorksOnce(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	code := f.code()
	offer, err := f.service.InspectShareCode(ctx, f.lisa, Scope{}, " "+strings.ToLower(code)+" ")
	if err != nil || offer != (ShareOffer{NodeName: "Frankfurt eu-1", Region: "eu"}) {
		t.Fatalf("what the code gives: %+v %v", offer, err)
	}
	if _, err = f.service.AddSharedServer(ctx, f.bob, Scope{}, code); !errors.Is(err, ErrAlreadyShared) {
		t.Fatalf("the owner used the code: %v", err)
	}
	added, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, code)
	if err != nil || added.Name != "Frankfurt eu-1" || added.Region != "eu" || added.RegionName != "eu" || added.Address != "93.184.216.35" || !added.Ready || !added.Tunnels || !added.Relay {
		t.Fatalf("added: %+v %v", added, err)
	}
	if _, err = f.service.AddSharedServer(ctx, f.carol, Scope{}, code); !errors.Is(err, ErrShareCode) {
		t.Fatalf("the code worked twice: %v", err)
	}
	second := f.code()
	if _, err = f.service.AddSharedServer(ctx, f.lisa, Scope{}, second); !errors.Is(err, ErrAlreadyShared) {
		t.Fatalf("added twice: %v", err)
	}
	// That refusal left the code for Carol.
	if _, err = f.service.InspectShareCode(ctx, f.carol, Scope{}, second); err != nil {
		t.Fatalf("a refusal used the code up: %v", err)
	}
	f.exec(`UPDATE paperboat.selfhost_share_codes SET expires_at=now()-interval '1 second' WHERE server_id=$1`, f.server)
	if _, err = f.service.AddSharedServer(ctx, f.carol, Scope{}, second); !errors.Is(err, ErrShareCode) {
		t.Fatalf("an expired code worked: %v", err)
	}
	// Whoever made it lost their account in the meantime.
	third := f.code()
	f.exec(`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, f.bob)
	if _, err = f.service.AddSharedServer(ctx, f.carol, Scope{}, third); !errors.Is(err, ErrShareCode) {
		t.Fatalf("a banned account's code worked: %v", err)
	}
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.bob)
	if f.one(`SELECT coalesce(bool_or(c::text LIKE '%'||$1||'%'),false)::text FROM paperboat.selfhost_share_codes c`, strings.ReplaceAll(third, "-", "")) != "false" {
		t.Fatal("the code itself is stored")
	}
	for _, typed := range []string{"", "x", strings.Repeat("A", 4096), "0000-0000-0000-0000"} {
		if _, err = f.service.InspectShareCode(ctx, f.carol, Scope{}, typed); !errors.Is(err, ErrShareCode) {
			t.Fatalf("code %.20q: %v", typed, err)
		}
	}
}

// What an added account may see and do on a node, and what a stranger may: only its own use of it.
func TestAnAddedAccountSeesAndChangesOnlyItsOwnUse(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	shared := f.share(f.lisa)
	f.exec(`INSERT INTO paperboat.selfhost_update_requests(node_id,id,target_version,requested_by,state,detail,support_reference,created_at,updated_at) VALUES($1,$2,'2026.12.24.1',$3,'failed','bobs private detail','bobs-reference',now(),now())`, f.edge, "upd_"+f.stamp, f.bob)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id=$1`, f.edge) })

	// Everything only the owner may do answers an added account exactly as it answers a stranger.
	off := false
	installation := f.one(`SELECT id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel'`, f.server)
	for name, attempt := range map[string]func(actor string) error{
		"read": func(a string) error { _, err := f.service.GetServer(ctx, a, f.server); return err },
		"change": func(a string) error {
			_, err := f.service.ChangeServer(ctx, a, f.server, ServerChange{Tunnels: &off})
			return err
		},
		"remove":      func(a string) error { return f.service.RemoveServer(ctx, a, f.server) },
		"update":      func(a string) error { _, err := f.service.UpdateServer(ctx, a, f.server, "2026.12.24.1"); return err },
		"check ports": func(a string) error { _, err := f.service.CheckServerPorts(ctx, a, f.server); return err },
		"share on":    func(a string) error { _, err := f.service.CreateShareCode(ctx, a, f.server); return err },
	} {
		for _, actor := range []string{f.lisa, f.carol} {
			if err := attempt(actor); !errors.Is(err, ErrServerNotFound) {
				t.Errorf("%s by %s: %v", name, actor, err)
			}
		}
	}
	for name, attempt := range map[string]func() error{
		"installation":        func() error { _, err := f.service.GetInstallation(ctx, f.lisa, installation, false); return err },
		"remove installation": func() error { return f.service.RemoveScoped(ctx, f.lisa, installation, false) },
		"bobs servers": func() error {
			_, err := f.service.ListServers(ctx, f.lisa, Scope{Kind: "account", ID: f.bob})
			return err
		},
		"bobs regions": func() error {
			_, err := f.service.ListRegions(ctx, f.lisa, Scope{Kind: "account", ID: f.bob})
			return err
		},
		"carols shared": func() error {
			_, err := f.service.ListSharedServers(ctx, f.lisa, Scope{Kind: "account", ID: f.carol})
			return err
		},
	} {
		if err := attempt(); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	for _, actor := range []string{f.lisa, f.carol} {
		if list, err := f.service.List(ctx, actor); err != nil || len(list) != 0 {
			t.Errorf("%s lists Bob's installations: %+v %v", actor, list, err)
		}
	}
	if _, err := f.service.ChangeSharedServer(ctx, f.carol, Scope{}, f.server, SharedServerChange{Tunnels: &off}); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("a stranger turned something off: %v", err)
	}
	if err := f.service.LeaveSharedServer(ctx, f.carol, Scope{}, f.server); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("a stranger left: %v", err)
	}

	// Neither learns the other's account, and Lisa nothing about Bob's update, his other nodes or the name he gave the region.
	f.useOwnRegion(f.lisa)
	regions, err := f.service.OwnTunnelRegions(ctx, f.lisa, Scope{}, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.service.ListRegions(ctx, f.lisa, Scope{})
	if err != nil || len(own) != 1 || own[0].ID != "eu" || own[0].Machines != 1 || own[0].Ready != 1 {
		t.Fatalf("Lisa's regions: %+v %v", own, err)
	}
	seenByLisa, _ := json.Marshal([]any{shared, regions, own})
	servers, err := f.service.ListServers(ctx, f.bob, Scope{})
	if err != nil || len(servers) != 1 {
		t.Fatalf("Bob's servers: %+v %v", servers, err)
	}
	seenByBob, _ := json.Marshal(servers)
	for _, secret := range []string{f.bob, "Bob B", "@example.test", "bobs private detail", "bobs-reference", "secret lair", installation} {
		if strings.Contains(string(seenByLisa), secret) {
			t.Errorf("Lisa sees %q in %s", secret, seenByLisa)
		}
	}
	if strings.Contains(string(seenByBob), f.lisa) || strings.Contains(string(seenByBob), "Lisa") || strings.Contains(string(seenByBob), "@") {
		t.Errorf("Bob sees who Lisa is: %s", seenByBob)
	}
	// Her name for the region is hers alone.
	name := "Holiday"
	if v, err := f.service.ChangeSharedServer(ctx, f.lisa, Scope{}, f.server, SharedServerChange{RegionName: &name}); err != nil || v.RegionName != name {
		t.Fatalf("her name for the region: %+v %v", v, err)
	}
	if list, err := f.service.ListRegions(ctx, f.bob, Scope{}); err != nil || len(list) != 1 || list[0].Name != "Bobs secret lair" {
		t.Fatalf("Bob's regions: %+v %v", list, err)
	}
	// What each did is in their own activity only.
	if n := f.one(`SELECT count(*)::text FROM paperboat.audit_events WHERE event_type LIKE 'server.shar%' AND activity_workspace_id='personal:'||$1`, f.bob); n != "0" {
		t.Errorf("%s of Lisa's actions are in Bob's activity", n)
	}
	if n := f.one(`SELECT count(*)::text FROM paperboat.audit_events WHERE event_type='server.shared_added' AND activity_workspace_id='personal:'||$1`, f.lisa); n != "1" {
		t.Errorf("Lisa's activity has %s additions", n)
	}
}

func TestOnlyAccountsOfANodeSendTrafficOverIt(t *testing.T) {
	f := newSharedFixture(t)
	f.share(f.lisa)
	f.useOwnRegion(f.bob)
	f.useOwnRegion(f.lisa)
	if _, err := f.service.SetEdgePair(t.Context(), f.carol, Scope{}, "self_hosted", "eu", ""); err == nil {
		t.Fatal("a stranger chose Bob's region")
	}
	for account, want := range map[string]bool{f.bob: true, f.lisa: true, f.carol: false} {
		if got := f.mayUse(account, "relay"); got != want {
			t.Errorf("%s over the relay: %v", account, got)
		}
		if got := f.mayUse(account, "tunnel"); got != want {
			t.Errorf("%s over the edge: %v", account, got)
		}
	}
	// Even a pool that names the node, stored some other way, opens nothing.
	f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) SELECT 'account',$1,'tunnel','self-hosted-only',array_agg(id) FROM paperboat.selfhost_installations WHERE server_id=$2`, f.carol, f.server)
	if f.mayUse(f.carol, "tunnel") {
		t.Error("a stranger's pool opened Bob's edge")
	}
	if got := f.one(`SELECT coalesce(paperboat.own_region_ip_v1('account',$1,'eu'),'none')`, f.carol); got != "none" {
		t.Errorf("a stranger's domain would lead to Bob's node: %s", got)
	}
	if got := f.one(`SELECT coalesce(paperboat.own_region_ip_v1('account',$1,'eu'),'none')`, f.lisa); got != "93.184.216.35" {
		t.Errorf("Lisa's region leads to %s", got)
	}

	// One number, one tunnel on the node: who takes it first has it, and the other is not told by whom.
	if err := f.tunnel(f.bob, "bobs-game", 21001); err != nil {
		t.Fatal(err)
	}
	err := f.tunnel(f.lisa, "lisas-game", 21001)
	if err == nil || !strings.Contains(err.Error(), "already used by another tunnel") || strings.Contains(err.Error(), "bob") || strings.Contains(err.Error(), f.bob) {
		t.Fatalf("Lisa takes Bob's number: %v", err)
	}
	if err = f.tunnel(f.lisa, "lisas-web", 21002); err != nil {
		t.Fatal(err)
	}
	if err = f.tunnel(f.bob, "bobs-web", 21002); err == nil || strings.Contains(err.Error(), "lisa") {
		t.Fatalf("Bob takes Lisa's number: %v", err)
	}

	// Bob is banned: his own traffic is refused by tunnel owner (controlplane/ingress.go); the node goes on for Lisa.
	f.exec(`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, f.bob)
	if !f.mayUse(f.lisa, "tunnel") || !f.mayUse(f.lisa, "relay") || !f.runs().Tunnels {
		t.Error("banning the owner stopped the other account")
	}
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.bob)
}

func TestEachAccountHasItsOwnSwitches(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	f.share(f.lisa)
	f.useOwnRegion(f.bob)
	f.useOwnRegion(f.lisa)
	off, on := false, true
	draining := func(node string) bool { _, deadline := f.nodeState(node); return deadline != nil }

	// Bob turns both off: only his work leaves, and the node goes on running for Lisa without a drain.
	v, err := f.service.ChangeServer(ctx, f.bob, f.server, ServerChange{Tunnels: &off, Relay: &off})
	if err != nil || v.Tunnels.On || v.Relay.On {
		t.Fatalf("Bob's switches: %+v %v", v, err)
	}
	if draining(f.edge) || draining(f.relay) || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
		t.Fatalf("Bob's switches stopped the node: %+v", f.runs())
	}
	if f.mayUse(f.bob, "tunnel") || f.mayUse(f.bob, "relay") || !f.mayUse(f.lisa, "tunnel") || !f.mayUse(f.lisa, "relay") {
		t.Fatal("the wrong account's traffic left")
	}
	if len(v.Ports.Rules) == 0 {
		t.Fatal("the ports it still needs for Lisa are not listed")
	}
	// Lisa turns the relay off: she was the last one, so it drains and stops.
	if s, err := f.service.ChangeSharedServer(ctx, f.lisa, Scope{}, f.server, SharedServerChange{Relay: &off}); err != nil || s.Relay || !s.Tunnels || !s.Ready {
		t.Fatalf("Lisa's switches: %+v %v", s, err)
	}
	if !draining(f.relay) || draining(f.edge) {
		t.Fatal("the relay nobody needs goes on, or the edge Lisa needs stops")
	}
	if !f.mayUse(f.lisa, "relay") || f.mayUse(f.bob, "relay") {
		t.Fatal("while it drains, only Lisa's own traffic may go on: Bob left before")
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id=$1`, f.relay)
	if f.runs() != (ServerRun{Tunnels: true}) {
		t.Fatalf("after the drain it runs %+v", f.runs())
	}
	// Bob turns the relay on again: back in service for him, still off for Lisa.
	if _, err = f.service.ChangeServer(ctx, f.bob, f.server, ServerChange{Relay: &on, Tunnels: &on}); err != nil {
		t.Fatal(err)
	}
	if draining(f.relay) || !f.mayUse(f.bob, "relay") || f.mayUse(f.lisa, "relay") || !f.mayUse(f.bob, "tunnel") {
		t.Fatal("turning it on again is not Bob's alone")
	}
	// Lisa turns tunnels off: Bob keeps his.
	if _, err = f.service.ChangeSharedServer(ctx, f.lisa, Scope{}, f.server, SharedServerChange{Tunnels: &off}); err != nil {
		t.Fatal(err)
	}
	if draining(f.edge) || !f.mayUse(f.bob, "tunnel") || f.mayUse(f.lisa, "tunnel") {
		t.Fatal("Lisa's switch changed something for Bob")
	}
}

func TestAnAccountLeavesWithoutTouchingTheOthers(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	for _, account := range []string{f.lisa, f.carol} {
		f.share(account)
	}
	for _, account := range []string{f.bob, f.lisa, f.carol} {
		f.useOwnRegion(account)
	}
	for account, tunnel := range map[string]int{f.bob: 21001, f.lisa: 21002, f.carol: 21003} {
		if err := f.tunnel(account, strconv.Itoa(tunnel), tunnel); err != nil {
			t.Fatal(err)
		}
	}
	held := func(account string) string {
		return f.one(`SELECT count(*)::text FROM paperboat.tunnel_public_ports WHERE pool='account:'||$1||':eu' AND owner='account:'||$2 AND released_at IS NULL`, f.bob, account)
	}
	if held(f.lisa) != "1" || held(f.carol) != "1" || held(f.bob) != "1" {
		t.Fatalf("numbers on the node: %s %s %s", held(f.bob), held(f.lisa), held(f.carol))
	}
	for _, account := range []string{f.lisa, f.carol} {
		if err := f.service.LeaveSharedServer(ctx, account, Scope{}, f.server); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{f.lisa, f.carol} {
		if f.mayUse(account, "tunnel") || f.mayUse(account, "relay") || held(account) != "0" {
			t.Errorf("%s still uses the node", account)
		}
		if list, err := f.service.ListSharedServers(ctx, account, Scope{}); err != nil || len(list) != 0 {
			t.Errorf("%s still lists it: %+v %v", account, list, err)
		}
	}
	if !f.mayUse(f.bob, "tunnel") || !f.mayUse(f.bob, "relay") || held(f.bob) != "1" || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
		t.Error("the owner lost something")
	}
	if state, deadline := f.nodeState(f.edge); state != "ready" || deadline != nil {
		t.Errorf("the node: %s %v", state, deadline)
	}
}

// Whoever has the node removes it: it goes on for the others without a break, with their numbers, and one of them has it. With
// nobody left it stops and waits for the next install line.
func TestRemovingANodeLeavesItToTheOthers(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	everyone := map[string]int{f.bob: 21001, f.lisa: 21002, f.carol: 21003}
	f.share(f.lisa)
	f.share(f.carol)
	for account, port := range everyone {
		f.useOwnRegion(account)
		if err := f.tunnel(account, strconv.Itoa(port), port); err != nil {
			t.Fatal(err)
		}
	}
	left := func(what, owner string, gone ...string) {
		t.Helper()
		if state, deadline := f.nodeState(f.edge); state != "ready" || deadline != nil || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
			t.Errorf("%s: the node is %s %v and runs %+v", what, state, deadline, f.runs())
		}
		for account, port := range everyone {
			uses := !slices.Contains(gone, account)
			if f.mayUse(account, "tunnel") != uses || f.mayUse(account, "relay") != uses {
				t.Errorf("%s: %s uses the node: want %v", what, account, uses)
			}
			held := f.one(`SELECT count(*)::text FROM paperboat.tunnel_public_ports WHERE pool='account:'||$1||':eu' AND port=$2 AND owner='account:'||$3 AND released_at IS NULL`, owner, port, account)
			if (held == "1") != uses {
				t.Errorf("%s: the number of %s is held %s times", what, account, held)
			}
			servers, err := f.service.ListServers(ctx, account, Scope{})
			if err != nil || (len(servers) == 1) != (account == owner) {
				t.Errorf("%s: %s has %+v %v", what, account, servers, err)
			}
			shared, err := f.service.ListSharedServers(ctx, account, Scope{})
			if err != nil || (len(shared) == 1) != (uses && account != owner) {
				t.Errorf("%s: %s shares %+v %v", what, account, shared, err)
			}
		}
	}
	// Lisa comes first, but in her own region somebody else has Carol's number: Carol gets the node.
	f.exec(`INSERT INTO paperboat.tunnel_public_ports(port,pool,tunnel_id,owner) VALUES(21003,'account:'||$1||':eu','tun_other_'||$2,'account:other_'||$2)`, f.lisa, f.stamp)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:other_'||$1`, f.stamp) })
	if err := f.service.RemoveServer(ctx, f.bob, f.server); err != nil {
		t.Fatal(err)
	}
	left("Bob removed it", f.carol, f.bob)
	if err := f.service.RemoveServer(ctx, f.bob, f.server); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("Bob removed it twice: %v", err)
	}
	// Carol deletes her account.
	f.exec(`DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:other_'||$1`, f.stamp)
	f.exec(`SELECT paperboat.selfhost_hand_over_v1(server_id) FROM paperboat.selfhost_servers WHERE scope_kind='account' AND scope_id=$1`, f.carol)
	f.exec(`SELECT paperboat.selfhost_leave_all_v1('account',$1)`, f.carol)
	left("Carol is deleted", f.lisa, f.bob, f.carol)
	if n := f.one(`SELECT count(*)::text FROM paperboat.announcements WHERE audience_value=ANY($1)`, []string{f.bob, f.lisa, f.carol}); n != "0" {
		t.Errorf("%s notices about each other", n)
	}
	// Nobody is left: both parts stop, and the machine is still known.
	if err := f.service.RemoveServer(ctx, f.lisa, f.server); err != nil {
		t.Fatal(err)
	}
	if f.mayUse(f.lisa, "tunnel") || f.mayUse(f.lisa, "relay") {
		t.Error("Lisa still uses it")
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id IN ($1,$2)`, f.edge, f.relay)
	if f.runs() != (ServerRun{}) {
		t.Errorf("a node nobody uses runs %+v", f.runs())
	}
	// An install line on the machine is all it takes to use it again; a second account's adds that one too.
	_, line := f.token("eu-9")
	for range 2 { // the same line again changes nothing
		if err := f.service.JoinNode(ctx, line, f.credentialOfNodes); err != nil {
			t.Fatal(err)
		}
	}
	if servers, err := f.service.ListServers(ctx, f.bob, Scope{}); err != nil || len(servers) != 1 || servers[0].ServerID != f.server || servers[0].ID != "eu-9" || !servers[0].Tunnels.On || !servers[0].Relay.On {
		t.Fatalf("Bob's again: %+v %v", servers, err)
	}
	bob := f.owner
	f.owner = f.lisa
	f.region("Mine", "eu")
	_, second := f.token("eu-1")
	f.owner = bob
	if err := f.service.JoinNode(ctx, second, f.credentialOfNodes); err != nil {
		t.Fatal(err)
	}
	f.serves(f.server, "93.184.216.35")
	if !f.mayUse(f.bob, "relay") || !f.mayUse(f.lisa, "relay") || f.mayUse(f.carol, "relay") || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
		t.Errorf("used again: Bob %v, Lisa %v, Carol %v, runs %+v", f.mayUse(f.bob, "relay"), f.mayUse(f.lisa, "relay"), f.mayUse(f.carol, "relay"), f.runs())
	}
	if shared, err := f.service.ListSharedServers(ctx, f.lisa, Scope{}); err != nil || len(shared) != 1 {
		t.Errorf("Lisa's again: %+v %v", shared, err)
	}
	// The line proves the account, the credential the machine: neither works alone or twice.
	wantJoinError(t, f.service.JoinNode(ctx, line, strings.Repeat("x", 43)), "join_refused")
	_, third := f.token("eu-10")
	wantJoinError(t, f.join(newServer(t, "eu"), line), "join_used")
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()-interval '1 second' WHERE slug='eu-10' AND scope_id=$1`, f.bob)
	wantJoinError(t, f.service.JoinNode(ctx, third, f.credentialOfNodes), "join_expired")
}

// A team's shared node also serves its members' own computers, as the team's own servers do, and only its managers add or leave one.
func TestATeamUsesASharedNode(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	team, member := "team-"+strings.ToLower(f.stamp[:8]), f.user("member")
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Lisas team',1)`, team, f.lisa)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, f.lisa, member)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_server_accounts WHERE scope_id=$1`, team)
		f.exec(`DELETE FROM paperboat.workspace_edge_wakes WHERE scope_id=$1`, team)
		f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		f.exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	scope, code := Scope{Kind: "team", ID: team}, f.code()
	if _, err := f.service.AddSharedServer(ctx, member, scope, code); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a member added a node for the team: %v", err)
	}
	if _, err := f.service.AddSharedServer(ctx, f.lisa, scope, code); err != nil {
		t.Fatal(err)
	}
	if !f.mayUse(member, "relay") || f.mayUse(f.carol, "relay") {
		t.Fatal("the team's relay serves the wrong people")
	}
	if err := f.service.LeaveSharedServer(ctx, member, scope, f.server); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a member left for the team: %v", err)
	}
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, member)
	if f.mayUse(member, "relay") {
		t.Fatal("someone who left the team still uses its node")
	}
}

// Two workspaces chose the same number, each on its own node. Sharing would put both on one node: it is refused, the code stays good,
// and once the number is free it works. The same when somebody comes back and finds the number taken.
func TestSharingNeverPutsOneNumberOnANodeTwice(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	f.useOwnRegion(f.bob)
	if err := f.tunnel(f.bob, "bobs", 21001); err != nil {
		t.Fatal(err)
	}
	// Lisa has a node of her own in a region with the same id.
	bob := f.owner
	f.owner = f.lisa
	f.region("Mine", "eu")
	_, token := f.token("lisas-1")
	if err := f.join(newServer(t, "eu"), token); err != nil {
		t.Fatal(err)
	}
	f.serves(f.one(`SELECT server_id FROM paperboat.selfhost_servers WHERE scope_id=$1`, f.lisa), "93.184.216.36")
	f.owner = bob
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "lisas", 21001); err != nil {
		t.Fatalf("the same number on another node: %v", err)
	}
	code := f.code()
	var taken *InvalidPairError
	if _, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, code); !errors.As(err, &taken) || strings.Contains(err.Error(), "bobs") {
		t.Fatalf("both tunnels on one node: %v", err)
	}
	if f.mayUse(f.lisa, "tunnel") {
		t.Fatal("a refused account uses the node")
	}
	f.exec(`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE public_tcp_port=21001 AND tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`, f.lisa)
	if err := f.tunnel(f.lisa, "lisas-new", 21002); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, code); err != nil {
		t.Fatalf("the code after the refusal: %v", err)
	}
	if err := f.service.LeaveSharedServer(ctx, f.lisa, Scope{}, f.server); err != nil {
		t.Fatal(err)
	}
	// A day later Bob takes the number she had there.
	f.exec(`UPDATE paperboat.tunnel_public_ports SET released_at=now()-interval '2 days' WHERE port=21002 AND released_at IS NOT NULL`)
	if err := f.tunnel(f.bob, "bobs-new", 21002); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, f.code()); !errors.As(err, &taken) {
		t.Fatalf("back on a node where her number is taken: %v", err)
	}
}

// Deleting an account or a team takes the way out of "Stop using this node": its numbers are free again, and a part nobody else needs stops.
func TestADeletedAccountLeavesTheNodesOfOthers(t *testing.T) {
	f := newSharedFixture(t)
	f.share(f.lisa)
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "web", 21002); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := f.service.ChangeServer(t.Context(), f.bob, f.server, ServerChange{Relay: &off}); err != nil {
		t.Fatal(err)
	}
	f.exec(`SELECT paperboat.selfhost_leave_all_v1('account',$1)`, f.lisa)
	if f.mayUse(f.lisa, "tunnel") || f.mayUse(f.lisa, "relay") {
		t.Error("a deleted account still uses the node")
	}
	if n := f.one(`SELECT count(*)::text FROM paperboat.tunnel_public_ports WHERE pool='account:'||$1||':eu' AND owner='account:'||$2 AND released_at IS NULL`, f.bob, f.lisa); n != "0" {
		t.Error("its number is still taken on the node")
	}
	if f.runs() != (ServerRun{Tunnels: true}) {
		t.Errorf("the node runs %+v: Bob needs tunnels, nobody needs the relay", f.runs())
	}
}
