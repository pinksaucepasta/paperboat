package selfhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// sharedFixture is Bob's server eu-1 in region eu, ready and reachable, and two accounts that have no node yet, each with an empty region.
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
	for _, account := range []string{f.lisa, f.carol} {
		f.regionFor(account, Scope{}, f.regionOf(account))
	}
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

// regionOf is the ID of the region account has the shared node in.
func (f *sharedFixture) regionOf(account string) string {
	return map[string]string{f.bob: "eu", f.lisa: "cabin", f.carol: "office"}[account]
}

func (f *sharedFixture) regionFor(account string, scope Scope, id string) {
	f.t.Helper()
	if _, err := f.service.CreateRegion(f.t.Context(), account, scope, "The "+id, id); err != nil {
		f.t.Fatal(err)
	}
}

// line is an install line of account's for node in region.
func (f *sharedFixture) line(account, region, node string) string {
	f.t.Helper()
	_, token, err := f.service.CreateJoin(f.t.Context(), account, Scope{}, region, node, "Node "+node, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

// holds counts the numbers account has on the node.
func (f *sharedFixture) holds(account string) string {
	f.t.Helper()
	return f.one(`SELECT count(*)::text FROM paperboat.tunnel_public_ports WHERE pool='node:'||(SELECT id FROM paperboat.selfhost_installations WHERE node_id=$1) AND owner='account:'||$2 AND released_at IS NULL`, f.edge, account)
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
	made, err := f.service.CreateShareCode(f.t.Context(), f.bob, Scope{}, f.server)
	if err != nil {
		f.t.Fatal(err)
	}
	return made.Code
}

// use uses a code as account does in the console: into region under the next number there, called as the console suggests.
func (f *sharedFixture) use(account string, scope Scope, code, region string) (Server, error) {
	f.t.Helper()
	kind, id, n := "account", account, "1"
	if scope.Kind != "" {
		kind, id = scope.Kind, scope.ID
	}
	n = f.one(`SELECT min(n)::text FROM generate_series(1,20) n WHERE NOT EXISTS(SELECT 1 FROM paperboat.selfhost_server_scopes WHERE scope_kind=$1 AND scope_id=$2 AND slug=$3::text||'-'||n)`, kind, id, region)
	return f.service.AddSharedServer(f.t.Context(), account, scope, code, region, n, "The "+region+" "+n)
}

func (f *sharedFixture) share(account string) Server {
	f.t.Helper()
	out, err := f.use(account, Scope{}, f.code(), f.regionOf(account))
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *sharedFixture) useOwnRegion(account string) {
	f.t.Helper()
	if _, err := f.service.SetEdgePair(f.t.Context(), account, Scope{}, "self_hosted", f.regionOf(account), ""); err != nil {
		f.t.Fatalf("%s goes to region %s: %v", account, f.regionOf(account), err)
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
	for region := range strings.SplitSeq(f.one(`SELECT coalesce(string_agg(DISTINCT region,','),'') FROM paperboat.own_node_regions_v1 WHERE scope_kind='account' AND scope_id=$1`, account), ",") {
		if region != "" {
			testutil.OwnRegionDomain(f.t, f.store.SQL(), account, "", region)
		}
	}
	_, err := f.store.SQL().ExecContext(f.t.Context(), `INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('rte_'||$1,$1,'default','tcp','managed',replace($1,'_','-')||'.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, id, account, port)
	return err
}

func TestAShareCodeWorksOnce(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	code := f.code()
	err := f.service.InspectShareCode(ctx, f.lisa, Scope{}, " "+strings.ToLower(code)+" ")
	if err != nil {
		t.Fatalf("the code: %v", err)
	}
	if err = f.service.InspectShareCode(ctx, f.bob, Scope{}, code); !errors.Is(err, ErrAlreadyShared) {
		t.Fatalf("an account that has it asked what the code gives: %v", err)
	}
	if _, err = f.use(f.bob, Scope{}, code, f.regionOf(f.bob)); !errors.Is(err, ErrAlreadyShared) {
		t.Fatalf("an account that has it used the code: %v", err)
	}
	// The node goes into a region of hers: Bob's is not known to her, by any answer.
	for _, region := range []string{"eu", "asia", ""} {
		if _, err = f.use(f.lisa, Scope{}, code, region); !errors.Is(err, ErrRegionNotFound) {
			t.Fatalf("into region %q: %v", region, err)
		}
	}
	added, err := f.use(f.lisa, Scope{}, code, f.regionOf(f.lisa))
	if err != nil || added.Name != "The cabin 1" || added.Region != "cabin" || added.Address != "93.184.216.35" || !added.Tunnels.Ready || !added.Relay.Ready || !added.Tunnels.On || !added.Relay.On || added.ServerID != f.server || added.ID != "cabin-1" {
		t.Fatalf("added: %+v %v", added, err)
	}
	if _, err = f.use(f.carol, Scope{}, code, f.regionOf(f.carol)); !errors.Is(err, ErrShareCode) {
		t.Fatalf("the code worked twice: %v", err)
	}
	second := f.code()
	if _, err = f.use(f.lisa, Scope{}, second, f.regionOf(f.lisa)); !errors.Is(err, ErrAlreadyShared) {
		t.Fatalf("added twice: %v", err)
	}
	// That refusal left the code for Carol.
	if err = f.service.InspectShareCode(ctx, f.carol, Scope{}, second); err != nil {
		t.Fatalf("a refusal used the code up: %v", err)
	}
	f.exec(`UPDATE paperboat.selfhost_share_codes SET expires_at=now()-interval '1 second' WHERE server_id=$1`, f.server)
	if _, err = f.use(f.carol, Scope{}, second, f.regionOf(f.carol)); !errors.Is(err, ErrShareCode) {
		t.Fatalf("an expired code worked: %v", err)
	}
	// Whoever made it lost their account in the meantime.
	third := f.code()
	f.exec(`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, f.bob)
	if _, err = f.use(f.carol, Scope{}, third, f.regionOf(f.carol)); !errors.Is(err, ErrShareCode) {
		t.Fatalf("a banned account's code worked: %v", err)
	}
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.bob)
	if f.one(`SELECT coalesce(bool_or(c::text LIKE '%'||$1||'%'),false)::text FROM paperboat.selfhost_share_codes c`, strings.ReplaceAll(third, "-", "")) != "false" {
		t.Fatal("the code itself is stored")
	}
	for _, typed := range []string{"", "x", strings.Repeat("A", 4096), "0000-0000-0000-0000"} {
		if err = f.service.InspectShareCode(ctx, f.carol, Scope{}, typed); !errors.Is(err, ErrShareCode) {
			t.Fatalf("code %.20q: %v", typed, err)
		}
	}
}

// manages does everything that can be done with the node as account, which has to work exactly when the account has it. It leaves
// the node as it was.
func (f *sharedFixture) manages(account string, has bool) {
	f.t.Helper()
	ctx, off, on := f.t.Context(), false, true
	f.service.PortProbeDial = func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }
	f.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id IN ($1,$2)`, f.edge, f.relay)
	name := "Called by " + f.one(`SELECT display_name FROM paperboat.users WHERE id=$1`, account)
	was, slug := "", ""
	if has {
		was = f.one(`SELECT name FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_id=$2`, f.server, account)
		slug = f.one(`SELECT slug FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_id=$2`, f.server, account)
	}
	installation := f.one(`SELECT id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel'`, f.server)
	for _, step := range []struct {
		what string
		do   func() (Server, error)
		done func(Server) bool
	}{
		{"read", func() (Server, error) { return f.service.GetServer(ctx, account, Scope{}, f.server, false) }, func(v Server) bool { return v.ServerID == f.server && len(v.Ports.Rules) > 0 }},
		{"rename", func() (Server, error) {
			return f.service.ChangeServer(ctx, account, Scope{}, f.server, ServerChange{Name: &name}, false)
		}, func(v Server) bool { return v.ID == slug && v.Name == name }},
		{"turn relay off", func() (Server, error) {
			return f.service.ChangeServer(ctx, account, Scope{}, f.server, ServerChange{Relay: &off}, false)
		}, func(v Server) bool { return !v.Relay.On && v.Tunnels.On }},
		{"turn relay on", func() (Server, error) {
			return f.service.ChangeServer(ctx, account, Scope{}, f.server, ServerChange{Relay: &on}, false)
		}, func(v Server) bool { return v.Relay.On && v.Relay.Until == nil }},
		{"check ports", func() (Server, error) { return f.service.CheckServerPorts(ctx, account, Scope{}, f.server, false) }, func(v Server) bool { return v.Ports.CheckedAt != nil }},
		{"update", func() (Server, error) {
			return f.service.UpdateServer(ctx, account, Scope{}, f.server, "2026.12.24.9", false)
		}, func(v Server) bool { return v.Update != nil && v.Update.State == "requested" }},
		{"make a code", func() (Server, error) {
			_, err := f.service.CreateShareCode(ctx, account, Scope{}, f.server)
			return Server{}, err
		}, func(Server) bool { return true }},
	} {
		v, err := step.do()
		if has && (err != nil || !step.done(v)) || !has && !errors.Is(err, ErrServerNotFound) {
			f.t.Errorf("%s by %s, who has the node: %v: %+v %v", step.what, account, has, v, err)
		}
	}
	if _, err := f.service.GetInstallation(ctx, account, installation, false); (err == nil) != has {
		f.t.Errorf("%s reads its installation: %v", account, err)
	}
	if list, err := f.service.ListScopedInventory(ctx, account, Scope{Kind: "account"}, false, InventoryOptions{}); err != nil || (len(list.Items) == 2) != has || has && (list.Items[0].ScopeID != account || list.Items[0].Region != f.regionOf(account)) {
		f.t.Errorf("%s lists %+v %v", account, list.Items, err)
	}
	if n := f.one(`SELECT count(*)::text FROM paperboat.audit_events WHERE event_type='server.update_requested' AND actor_user_id=$1 AND activity_workspace_id<>'personal:'||$1`, account); n != "0" {
		f.t.Errorf("what %s asked for is in the activity of another account", account)
	}
	f.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id IN ($1,$2)`, f.edge, f.relay)
	if has {
		for _, table := range []string{"selfhost_servers", "selfhost_server_accounts"} {
			f.exec(`UPDATE paperboat.`+table+` SET slug=$2,name=$4 WHERE server_id=$1 AND scope_id=$3`, f.server, slug, account, was)
		}
		f.serves(f.server, "93.184.216.35")
	}
}

// Everyone who has a node may do the same with it, a stranger nothing, and nobody learns who else has it.
func TestEveryAccountOfANodeMayDoTheSame(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	f.share(f.lisa)
	f.manages(f.bob, true)
	f.manages(f.lisa, true)
	f.manages(f.carol, false)
	if err := f.service.RemoveServer(ctx, f.carol, Scope{}, f.server, false); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("a stranger removed it: %v", err)
	}
	for name, attempt := range map[string]func() error{
		"bobs servers": func() error {
			_, err := allServers(f.service, ctx, f.lisa, Scope{Kind: "account", ID: f.bob}, false)
			return err
		},
		"the node as bob": func() error {
			_, err := f.service.GetServer(ctx, f.lisa, Scope{Kind: "account", ID: f.bob}, f.server, false)
			return err
		},
		"bobs regions": func() error {
			_, err := f.service.ListRegions(ctx, f.lisa, Scope{Kind: "account", ID: f.bob})
			return err
		},
	} {
		if err := attempt(); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A code of the second account works like one of the first, and only while that account has the node.
	made, err := f.service.CreateShareCode(ctx, f.lisa, Scope{}, f.server)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.use(f.carol, Scope{}, made.Code, f.regionOf(f.carol)); err != nil {
		t.Fatalf("Lisa's code: %v", err)
	}
	if err = f.service.RemoveServer(ctx, f.carol, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if made, err = f.service.CreateShareCode(ctx, f.lisa, Scope{}, f.server); err != nil {
		t.Fatal(err)
	}
	if err = f.service.RemoveServer(ctx, f.lisa, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if _, err = f.use(f.carol, Scope{}, made.Code, f.regionOf(f.carol)); !errors.Is(err, ErrShareCode) {
		t.Fatalf("a code of an account that left: %v", err)
	}
	f.share(f.lisa)

	f.useOwnRegion(f.lisa)
	seen := map[string]string{}
	for _, account := range []string{f.bob, f.lisa} {
		servers, err := allServers(f.service, ctx, account, Scope{}, false)
		if err != nil || len(servers) != 1 {
			t.Fatalf("%s has %+v %v", account, servers, err)
		}
		regions, err := f.service.ListRegions(ctx, account, Scope{})
		if err != nil || len(regions) != 1 || regions[0].ID != f.regionOf(account) || servers[0].Region != regions[0].ID || !strings.HasPrefix(servers[0].ID, regions[0].ID+"-") || regions[0].Machines != 1 || regions[0].Ready != 1 {
			t.Fatalf("regions of %s: %+v %v", account, regions, err)
		}
		tunnels, err := f.service.OwnTunnelRegions(ctx, account, Scope{}, "example.test")
		if err != nil {
			t.Fatal(err)
		}
		all, _ := json.Marshal([]any{servers, regions, tunnels})
		servers[0].ID, servers[0].Region, servers[0].Name, servers[0].CreatedAt = "", "", "", time.Time{} // each one's own
		node, _ := json.Marshal(servers)
		seen[account], seen[account+" all"] = string(node), string(all)
	}
	if seen[f.bob] != seen[f.lisa] {
		t.Errorf("the node is not the same for both:\n%s\n%s", seen[f.bob], seen[f.lisa])
	}
	for account, secrets := range map[string][]string{f.lisa: {f.bob, "Bob B", "secret lair", `"eu`, "@"}, f.bob: {f.lisa, "Lisa", "cabin", "@"}} {
		for _, secret := range secrets {
			if strings.Contains(seen[account+" all"], secret) {
				t.Errorf("%s sees %q in %s", account, secret, seen[account+" all"])
			}
		}
	}
	// Her name for the region is hers alone.
	if _, err := f.service.RenameRegion(ctx, f.lisa, Scope{}, f.regionOf(f.lisa), "Holiday"); err != nil {
		t.Fatal(err)
	}
	if list, err := f.service.ListRegions(ctx, f.bob, Scope{}); err != nil || len(list) != 1 || list[0].Name != "Bobs secret lair" {
		t.Fatalf("Bob's regions: %+v %v", list, err)
	}
	// Another account's node elsewhere keeps its own ID without revealing it.
	f.add("eu-2", "93.184.216.37")
	// A new version is told to everyone who has the node; how an update went only to whoever asked for it.
	f.exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,version,reported_at) VALUES($1,'edge','epoch','2026.12.24.1',now())`, f.edge)
	if err := f.service.NotifyNodeUpdates(ctx, func(context.Context, string, string) (string, string) { return "2026.12.24.9", "" }); err != nil {
		t.Fatal(err)
	}
	v, err := f.service.UpdateServer(ctx, f.lisa, Scope{}, f.server, "2026.12.24.9", false)
	if err != nil || v.Update == nil {
		t.Fatalf("Lisa's update: %+v %v", v, err)
	}
	if err = f.service.UpdateReport(ctx, f.credentialOfNodes, v.Update.ID, "succeeded", "", ""); err != nil {
		t.Fatal(err)
	}
	for account, want := range map[string]string{f.bob: "Update available", f.lisa: "Update available,Updated"} {
		if got := f.one(`SELECT coalesce(string_agg(split_part(title,':',1),',' ORDER BY seq),'') FROM paperboat.announcements WHERE audience_value=$1`, account); got != want {
			t.Errorf("notices of %s: %s, want %s", account, got, want)
		}
	}
	f.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id=$1`, f.edge)
}

// Each account calls the node what it likes and has it since it added it: nothing it reads says what Bob calls it, where he has it or
// when he added it. That stays so when Bob leaves and it takes his place.
func TestEachAccountCallsTheNodeWhatItLikes(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	const bobsDay = "2020-01-02"
	f.exec(`UPDATE paperboat.selfhost_servers SET created_at=$2::timestamptz WHERE server_id=$1`, f.server, bobsDay)
	f.exec(`UPDATE paperboat.selfhost_installations SET created_at=$2::timestamptz WHERE server_id=$1`, f.server, bobsDay)
	if _, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, f.code(), "cabin", "1", "  "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no name: %v", err)
	}
	added, err := f.service.AddSharedServer(ctx, f.lisa, Scope{}, f.code(), "cabin", "attic", "Lisas box")
	if err != nil || added.Name != "Lisas box" || added.ID != "cabin-attic" {
		t.Fatalf("added: %+v %v", added, err)
	}
	f.useOwnRegion(f.lisa)
	f.exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,version,reported_at) VALUES($1,'edge','epoch','2026.12.24.1',now())`, f.edge)
	if err := f.service.NotifyNodeUpdates(ctx, func(context.Context, string, string) (string, string) { return "2026.12.24.9", "" }); err != nil {
		t.Fatal(err)
	}
	v, err := f.service.UpdateServer(ctx, f.lisa, Scope{}, f.server, "2026.12.24.9", false)
	if err != nil || v.Update == nil {
		t.Fatalf("Lisa's update: %+v %v", v, err)
	}
	if err = f.service.UpdateReport(ctx, f.credentialOfNodes, v.Update.ID, "succeeded", "", ""); err != nil {
		t.Fatal(err)
	}
	// reads is everything the service tells account about the node.
	reads := func(account string) string {
		t.Helper()
		servers, err := allServers(f.service, ctx, account, Scope{}, false)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := f.service.ListScoped(ctx, account, Scope{Kind: "account", ID: account}, false)
		if err != nil || len(listed) != 2 {
			t.Fatalf("installations of %s: %+v %v", account, listed, err)
		}
		one, err := f.service.GetInstallation(ctx, account, listed[0].InstallationID, false)
		if err != nil {
			t.Fatal(err)
		}
		newest, err := f.service.ListScopedInventory(ctx, account, Scope{Kind: "account", ID: account}, false, InventoryOptions{Newest: true, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		cursor, err := base64.RawURLEncoding.DecodeString(newest.NextCursor)
		if err != nil || len(cursor) == 0 {
			t.Fatalf("cursor %q: %v", cursor, err)
		}
		pool, err := f.service.PoolScoped(ctx, account, "tunnel", Scope{})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal([]any{servers, listed, one, newest.Items, pool})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + string(cursor) +
			f.one(`SELECT coalesce(string_agg(title||' '||body,' '),'') FROM paperboat.announcements WHERE audience_value=$1`, account) +
			f.one(`SELECT coalesce(string_agg(to_jsonb(e)::text,' '),'') FROM paperboat.audit_events e WHERE activity_workspace_id='personal:'||$1 AND resource_type='selfhost_installation'`, account) +
			f.one(`SELECT coalesce(paperboat.node_name_v1($1,'account',$2),'')`, f.edge, account)
	}
	bobs := []string{"Frankfurt", "eu-1", `"eu"`, "secret lair", bobsDay, f.bob}
	check := func(when string) {
		t.Helper()
		seen := reads(f.lisa)
		for _, secret := range bobs {
			if strings.Contains(seen, secret) {
				t.Errorf("%s Lisa reads %q: %s", when, secret, seen)
			}
		}
		for _, hers := range []string{"Lisas box", "Updated: Lisas box", "Update available: Lisas box"} {
			if !strings.Contains(seen, hers) {
				t.Errorf("%s Lisa does not read %q: %s", when, hers, seen)
			}
		}
	}
	check("with Bob")
	if seen := reads(f.bob); strings.Contains(seen, "Lisas box") || strings.Contains(seen, "attic") || !strings.Contains(seen, "Update available: Frankfurt eu-1") {
		t.Errorf("Bob reads %s", seen)
	}
	renamed := "Lisas other name"
	if _, err = f.service.ChangeServer(ctx, f.lisa, Scope{}, f.server, ServerChange{Name: &renamed}, false); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.GetServer(ctx, f.bob, Scope{}, f.server, false); err != nil || got.Name != "Frankfurt eu-1" {
		t.Errorf("after Lisa renamed hers, Bob's is %q %v", got.Name, err)
	}
	renamed = "Lisas box"
	if _, err = f.service.ChangeServer(ctx, f.lisa, Scope{}, f.server, ServerChange{Name: &renamed}, false); err != nil {
		t.Fatal(err)
	}
	if err = f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	check("after Bob left")
	f.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id=$1`, f.edge)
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
	v, err := f.service.ChangeServer(ctx, f.bob, Scope{}, f.server, ServerChange{Tunnels: &off, Relay: &off}, false)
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
	if s, err := f.service.ChangeServer(ctx, f.lisa, Scope{}, f.server, ServerChange{Relay: &off}, false); err != nil || s.Relay.On || !s.Tunnels.On || !s.Tunnels.Ready {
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
	if _, err = f.service.ChangeServer(ctx, f.bob, Scope{}, f.server, ServerChange{Relay: &on, Tunnels: &on}, false); err != nil {
		t.Fatal(err)
	}
	if draining(f.relay) || !f.mayUse(f.bob, "relay") || f.mayUse(f.lisa, "relay") || !f.mayUse(f.bob, "tunnel") {
		t.Fatal("turning it on again is not Bob's alone")
	}
	// Lisa turns tunnels off: Bob keeps his.
	if _, err = f.service.ChangeServer(ctx, f.lisa, Scope{}, f.server, ServerChange{Tunnels: &off}, false); err != nil {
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
	if f.holds(f.lisa) != "1" || f.holds(f.carol) != "1" || f.holds(f.bob) != "1" {
		t.Fatalf("numbers on the node: %s %s %s", f.holds(f.bob), f.holds(f.lisa), f.holds(f.carol))
	}
	for _, account := range []string{f.lisa, f.carol} {
		if err := f.service.RemoveServer(ctx, account, Scope{}, f.server, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{f.lisa, f.carol} {
		if f.mayUse(account, "tunnel") || f.mayUse(account, "relay") || f.holds(account) != "0" {
			t.Errorf("%s still uses the node", account)
		}
		if list, err := allServers(f.service, ctx, account, Scope{}, false); err != nil || len(list) != 0 {
			t.Errorf("%s still lists it: %+v %v", account, list, err)
		}
	}
	if !f.mayUse(f.bob, "tunnel") || !f.mayUse(f.bob, "relay") || f.holds(f.bob) != "1" || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
		t.Error("the owner lost something")
	}
	if state, deadline := f.nodeState(f.edge); state != "ready" || deadline != nil {
		t.Errorf("the node: %s %v", state, deadline)
	}
}

// The last one who turned the roles off removes the node while it still drains: nothing of theirs stays on it.
func TestRemovingANodeThatDrainsLeavesNothing(t *testing.T) {
	f := newSharedFixture(t)
	ctx, off := t.Context(), false
	f.share(f.lisa)
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "21002", 21002); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{f.bob, f.lisa} {
		if _, err := f.service.ChangeServer(ctx, account, Scope{}, f.server, ServerChange{Tunnels: &off, Relay: &off}, false); err != nil {
			t.Fatal(err)
		}
	}
	left := func() string {
		return f.holds(f.lisa) + " ports, " + f.one(`SELECT count(*)||' relay ends' FROM paperboat.relay_pool_handovers WHERE node_id=$2 AND account_id=$1`, f.lisa, f.relay)
	}
	if _, deadline := f.nodeState(f.edge); deadline == nil || left() != "1 ports, 0 relay ends" {
		t.Fatalf("while it drains: %v, %s", deadline, left())
	}
	if err := f.service.RemoveServer(ctx, f.lisa, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if left() != "0 ports, 1 relay ends" {
		t.Errorf("after Lisa left: %s", left())
	}
}

// A rename or an update that was allowed a moment ago is refused when the node is removed before it is written.
func TestARemovedNodeIsNotChangedByWhatWasOnItsWay(t *testing.T) {
	f := newSharedFixture(t)
	ctx, name := t.Context(), "Lisas name"
	for what, change := range map[string]func() error{
		"rename": func() error {
			_, err := f.service.ChangeServer(ctx, f.lisa, Scope{}, f.server, ServerChange{Name: &name}, false)
			return err
		},
		"update": func() error {
			_, err := f.service.UpdateServer(ctx, f.lisa, Scope{}, f.server, "2026.12.24.9", false)
			return err
		},
	} {
		f.share(f.lisa)
		tx, err := f.store.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `SELECT 1 FROM paperboat.selfhost_servers WHERE server_id=$1 FOR UPDATE`, f.server); err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=$1 AND scope_id=$2`, f.server, f.lisa)
		}
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- change() }()
		select { // it waits for the lock
		case err = <-done:
			_ = tx.Rollback()
			t.Fatalf("%s did not wait: %v", what, err)
		case <-time.After(time.Second):
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err = <-done; !errors.Is(err, ErrServerNotFound) {
			t.Errorf("%s after Lisa's use ended: %v", what, err)
		}
	}
	if got := f.one(`SELECT name||(SELECT count(*) FROM paperboat.selfhost_update_requests WHERE node_id IN ($2,$3)) FROM paperboat.selfhost_servers WHERE server_id=$1`, f.server, f.edge, f.relay); got == name+"0" || !strings.HasSuffix(got, "0") {
		t.Errorf("the node was changed: %s", got)
	}
}

// A code ends with the use of the account that made it, also when that account comes back.
func TestRemovingANodeEndsItsCodes(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	f.share(f.lisa)
	made, err := f.service.CreateShareCode(ctx, f.lisa, Scope{}, f.server)
	if err != nil {
		t.Fatal(err)
	}
	other := f.code()
	if err := f.service.RemoveServer(ctx, f.lisa, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	f.share(f.lisa)
	if _, err := f.use(f.carol, Scope{}, made.Code, f.regionOf(f.carol)); !errors.Is(err, ErrShareCode) {
		t.Errorf("Lisa's old code: %v", err)
	}
	if _, err := f.use(f.carol, Scope{}, other, f.regionOf(f.carol)); err != nil {
		t.Errorf("Bob's code: %v", err)
	}
}

// Whoever has the node removes it: it goes on for the others without a break, with their numbers and in their own regions, and one of them has it. With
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
	left := func(what string, gone ...string) {
		t.Helper()
		if state, deadline := f.nodeState(f.edge); state != "ready" || deadline != nil || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
			t.Errorf("%s: the node is %s %v and runs %+v", what, state, deadline, f.runs())
		}
		for account, port := range everyone {
			uses := !slices.Contains(gone, account)
			if f.mayUse(account, "tunnel") != uses || f.mayUse(account, "relay") != uses {
				t.Errorf("%s: %s uses the node: want %v", what, account, uses)
			}
			if held := f.holds(account); (held == "1") != uses {
				t.Errorf("%s: number %d of %s is held %s times", what, port, account, held)
			}
			servers, err := allServers(f.service, ctx, account, Scope{}, false)
			if err != nil || (len(servers) == 1) != uses || uses && servers[0].Region != f.regionOf(account) {
				t.Errorf("%s: %s has %+v %v", what, account, servers, err)
			}
			f.manages(account, uses)
		}
	}
	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	left("Bob removed it", f.bob)
	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("Bob removed it twice: %v", err)
	}
	// Lisa, who has it now, deletes her account.
	f.exec(`SELECT paperboat.selfhost_hand_over_v1(server_id) FROM paperboat.selfhost_servers WHERE scope_kind='account' AND scope_id=$1`, f.lisa)
	f.exec(`SELECT paperboat.selfhost_leave_all_v1('account',$1)`, f.lisa)
	left("Lisa is deleted", f.bob, f.lisa)
	if n := f.one(`SELECT count(*)::text FROM paperboat.announcements WHERE audience_value=ANY($1)`, []string{f.bob, f.lisa, f.carol}); n != "0" {
		t.Errorf("%s notices about each other", n)
	}
	// Nobody is left: both parts stop, and the machine is still known.
	if err := f.service.RemoveServer(ctx, f.carol, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if f.mayUse(f.carol, "tunnel") || f.mayUse(f.carol, "relay") {
		t.Error("Carol still uses it")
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
	if servers, err := allServers(f.service, ctx, f.bob, Scope{}, false); err != nil || len(servers) != 1 || servers[0].ServerID != f.server || servers[0].ID != "eu-9" || !servers[0].Tunnels.On || !servers[0].Relay.On {
		t.Fatalf("Bob's again: %+v %v", servers, err)
	}
	if err := f.service.JoinNode(ctx, f.line(f.lisa, "cabin", "4"), f.credentialOfNodes); err != nil {
		t.Fatal(err)
	}
	f.serves(f.server, "93.184.216.35")
	if !f.mayUse(f.bob, "relay") || !f.mayUse(f.lisa, "relay") || f.mayUse(f.carol, "relay") || f.runs() != (ServerRun{Tunnels: true, Relay: true}) {
		t.Errorf("used again: Bob %v, Lisa %v, Carol %v, runs %+v", f.mayUse(f.bob, "relay"), f.mayUse(f.lisa, "relay"), f.mayUse(f.carol, "relay"), f.runs())
	}
	if servers, err := allServers(f.service, ctx, f.lisa, Scope{}, false); err != nil || len(servers) != 1 || servers[0].ID != "cabin-4" || servers[0].Region != "cabin" {
		t.Errorf("Lisa's again: %+v %v", servers, err)
	}
	// The line proves the account, the credential the machine: neither works alone or twice.
	wantJoinError(t, f.service.JoinNode(ctx, line, strings.Repeat("x", 43)), "join_refused")
	_, third := f.token("eu-10")
	wantJoinError(t, f.join(newServer(t, "eu"), line), "join_used")
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()-interval '1 second' WHERE slug='eu-10' AND scope_id=$1`, f.bob)
	wantJoinError(t, f.service.JoinNode(ctx, third, f.credentialOfNodes), "join_expired")
}

// A node nobody has any more is checked like a new one before a workspace gets it. Asking first changes nothing, and the same line run
// twice at once adds it once.
func TestANodeNobodyHasIsCheckedLikeANewOne(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	_, late := f.token("eu-2")
	_, good := f.token("eu-3")
	f.add("eu-2", "93.184.216.36")
	f.region("Asia", "asia")
	elsewhere := f.line(f.bob, "asia", "1")
	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	for _, use := range []func(context.Context, string, string) error{f.service.CheckNode, f.service.JoinNode} {
		err := use(ctx, late, f.credentialOfNodes)
		wantJoinError(t, err, "join_refused")
		if !strings.Contains(err.Error(), `Another node is "eu-2" already`) {
			t.Error(err)
		}
	}
	if err := f.service.CheckNode(ctx, good, f.credentialOfNodes); err != nil {
		t.Fatal(err)
	}
	if n := f.one(`SELECT count(*)::text FROM paperboat.selfhost_server_scopes WHERE server_id=$1`, f.server); n != "0" {
		t.Fatal("asking gave the node to somebody")
	}
	twice := make(chan error, 2)
	for range 2 {
		go func() { twice <- f.service.JoinNode(ctx, good, f.credentialOfNodes) }()
	}
	for range 2 {
		if err := <-twice; err != nil {
			t.Errorf("the same line twice at once: %v", err)
		}
	}
	if name := f.one(`SELECT scope_id||'/'||slug FROM paperboat.selfhost_servers WHERE server_id=$1`, f.server); name != f.bob+"/eu-3" {
		t.Errorf("the node is %s", name)
	}
	// It goes into whichever region the line is for, not only the one it was in.
	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if err := f.service.JoinNode(ctx, elsewhere, f.credentialOfNodes); err != nil {
		t.Fatal(err)
	}
	if got := f.one(`SELECT slug||' in '||paperboat.node_region_v1($2,'account',$3) FROM paperboat.selfhost_servers WHERE server_id=$1`, f.server, f.edge, f.bob); got != "asia-1 in asia" {
		t.Errorf("the node is %s", got)
	}
}

// A team's shared node serves its members' logins over its relay (not a member's personal workspace edges), stops serving when the team
// is suspended or a member leaves, and only its managers add or leave one.
func TestATeamUsesASharedNode(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	scope, member := f.lisasTeam("member")
	team, code := scope.ID, f.code()
	if _, err := f.use(member, scope, code, "lab"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a member added a node for the team: %v", err)
	}
	if _, err := f.use(f.lisa, scope, code, "lab"); err != nil {
		t.Fatal(err)
	}
	if !f.mayUse(member, "relay") || f.mayUse(f.carol, "relay") {
		t.Fatal("the team's relay serves the wrong people")
	}
	// Two accounts and a team have it in three regions; a member's personal workspace does not use the team's edge.
	f.share(f.lisa)
	if _, err := f.service.SetEdgePair(ctx, member, Scope{}, "self_hosted", "lab", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a member's personal workspace used the team's region: %v", err)
	}
	if got, err := f.service.OwnTunnelRegions(ctx, member, Scope{}, "example.test"); err != nil || len(got.Regions) != 0 {
		t.Errorf("a member's personal regions: %+v %v, want none", got, err)
	}
	if got, err := f.service.OwnTunnelRegions(ctx, member, scope, "example.test"); err != nil || len(got.Regions) != 0 {
		t.Errorf("the team's regions before pairing: %+v %v, want none", got, err)
	}
	f.useOwnRegion(f.bob)
	f.useOwnRegion(f.lisa)
	if _, err := f.service.SetEdgePair(ctx, f.lisa, scope, "self_hosted", "lab", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`, team)
		f.exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, team)
	})
	f.places(f.edge, map[Scope]string{{"account", f.bob}: "eu", {"account", f.lisa}: "cabin", scope: "lab", {"account", f.carol}: "none"})
	// The member's logins use the team's relay for the team's connections, so its region is known to them; no tunnel of their own comes in there.
	if got := f.one(`SELECT coalesce(paperboat.node_region_v1(id,'account',$2),'none')||' '||(paperboat.edge_entry_v1(id,$2,NULL,'lab')=ANY(paperboat.node_entries_v1(id)))::text FROM paperboat.control_tunnel_nodes WHERE id=$1`, f.edge, member); got != "lab false" {
		t.Errorf("a member's personal workspace has the node as %q", got)
	}
	if got, err := f.service.OwnTunnelRegions(ctx, member, scope, "example.test"); err != nil || len(got.Regions) != 1 || got.Regions[0].ID != "lab" || got.Regions[0].Name != "The lab" || got.DefaultHostname != "" {
		t.Errorf("the team's regions: %+v %v", got, err)
	}
	// While the team is suspended its server does not serve the team or its members.
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, team)
	if f.mayUse(member, "relay") {
		t.Fatal("a suspended team's relay still serves a member")
	}
	if usable := f.one(`SELECT paperboat.selfhost_node_usable_v1(id,'team',$2)::text FROM paperboat.selfhost_installations WHERE node_id=$1`, f.edge, team); usable != "false" {
		t.Fatal("a suspended team's edge still serves the team")
	}
	f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team)
	if err := f.service.RemoveServer(ctx, member, scope, f.server, false); !errors.Is(err, ErrUnauthorized) {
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
	f.lisasOwn()
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "lisas", 21001); err != nil {
		t.Fatalf("the same number on another node: %v", err)
	}
	code := f.code()
	var taken *InvalidPairError
	if _, err := f.use(f.lisa, Scope{}, code, f.regionOf(f.lisa)); !errors.As(err, &taken) || strings.Contains(err.Error(), "bobs") {
		t.Fatalf("both tunnels on one node: %v", err)
	}
	if f.mayUse(f.lisa, "tunnel") {
		t.Fatal("a refused account uses the node")
	}
	f.exec(`UPDATE paperboat.tunnel_routes SET desired_state='deleted',deleted_at=now() WHERE public_tcp_port=21001 AND tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`, f.lisa)
	if err := f.tunnel(f.lisa, "lisas-new", 21002); err != nil {
		t.Fatal(err)
	}
	if _, err := f.use(f.lisa, Scope{}, code, f.regionOf(f.lisa)); err != nil {
		t.Fatalf("the code after the refusal: %v", err)
	}
	if err := f.service.RemoveServer(ctx, f.lisa, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	// A day later Bob takes the number she had there.
	f.exec(`UPDATE paperboat.tunnel_public_ports SET released_at=now()-interval '2 days' WHERE port=21002 AND released_at IS NOT NULL`)
	if err := f.tunnel(f.bob, "bobs-new", 21002); err != nil {
		t.Fatal(err)
	}
	if _, err := f.use(f.lisa, Scope{}, f.code(), f.regionOf(f.lisa)); !errors.As(err, &taken) {
		t.Fatalf("back on a node where her number is taken: %v", err)
	}
}

// Deleting an account or a team takes the way out of Remove: its numbers are free again, and a part nobody else needs stops.
func TestADeletedAccountLeavesTheNodesOfOthers(t *testing.T) {
	f := newSharedFixture(t)
	f.share(f.lisa)
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "web", 21002); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := f.service.ChangeServer(t.Context(), f.bob, Scope{}, f.server, ServerChange{Relay: &off}, false); err != nil {
		t.Fatal(err)
	}
	f.exec(`SELECT paperboat.selfhost_leave_all_v1('account',$1)`, f.lisa)
	if f.mayUse(f.lisa, "tunnel") || f.mayUse(f.lisa, "relay") {
		t.Error("a deleted account still uses the node")
	}
	if f.holds(f.lisa) != "0" {
		t.Error("its number is still taken on the node")
	}
	if f.runs() != (ServerRun{Tunnels: true}) {
		t.Errorf("the node runs %+v: Bob needs tunnels, nobody needs the relay", f.runs())
	}
}

// lisasOwn gives Lisa a node of her own, cabin-1, and returns its tunnel node.
func (f *sharedFixture) lisasOwn() (edge string) {
	f.t.Helper()
	if err := f.join(newServer(f.t, "cabin"), f.line(f.lisa, "cabin", "1")); err != nil {
		f.t.Fatal(err)
	}
	server := f.one(`SELECT server_id FROM paperboat.selfhost_servers WHERE scope_id=$1`, f.lisa)
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, server) })
	f.serves(server, "93.184.216.36")
	return f.one(`SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel'`, server)
}

// places checks in which region each workspace has node, and that the node's edge, which knows only the region it was installed with,
// listens for the tunnels of exactly that region.
func (f *sharedFixture) places(node string, want map[Scope]string) {
	f.t.Helper()
	for scope, region := range want {
		if got := f.one(`SELECT coalesce(paperboat.node_region_v1($1,$2,$3),'none')`, node, scope.Kind, scope.ID); got != region {
			f.t.Errorf("%v has the node in %s, want %s", scope, got, region)
		}
		for _, entry := range want {
			listens := f.one(`SELECT (paperboat.edge_entry_v1(id,CASE WHEN $2='account' THEN $3 END,CASE WHEN $2='team' THEN $3 END,$4)=ANY(paperboat.node_entries_v1(id)))::text FROM paperboat.control_tunnel_nodes WHERE id=$1`, node, scope.Kind, scope.ID, entry)
			if (listens == "true") != (entry == region && region != "none") {
				f.t.Errorf("the edge listens for a tunnel of %v in %s: %s", scope, entry, listens)
			}
		}
	}
}

// Bob's node and Lisa's own are one region of hers: her tunnels come in on both, with their number on both, and each takes over for the
// other. Bob's region stays Bob's, also when the node goes from him to her.
func TestASharedNodeBacksUpTheOnesOfItsNewRegion(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	own := f.lisasOwn()
	if added := f.share(f.lisa); added.ID != "cabin-2" || added.Region != "cabin" {
		t.Fatalf("beside cabin-1 it is %+v", added)
	}
	f.useOwnRegion(f.bob)
	f.useOwnRegion(f.lisa)
	bob, lisa := Scope{"account", f.bob}, Scope{"account", f.lisa}
	f.places(f.edge, map[Scope]string{bob: "eu", lisa: "cabin"})
	f.places(own, map[Scope]string{bob: "none", lisa: "cabin"})
	if regions, err := f.service.ListRegions(ctx, f.lisa, Scope{}); err != nil || len(regions) != 1 || regions[0].Machines != 2 || regions[0].Ready != 2 {
		t.Fatalf("Lisa's regions: %+v %v", regions, err)
	}
	// A number of hers is hers on both nodes, and Bob's on his node cannot be one of them.
	if err := f.tunnel(f.lisa, "lisas", 21001); err != nil {
		t.Fatal(err)
	}
	if got := f.one(`SELECT count(*)::text FROM paperboat.tunnel_public_ports WHERE port=21001 AND released_at IS NULL AND pool LIKE 'node:%'`); got != "2" {
		t.Errorf("her number is claimed on %s nodes", got)
	}
	if err := f.tunnel(f.bob, "bobs", 21001); err == nil {
		t.Error("Bob has Lisa's number on the shared node")
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET transports=ARRAY['http3','http2'],carrier_endpoint_host='edge.example.test',carrier_endpoint_tcp_port=7272,carrier_endpoint_quic_port=7273,
 carrier_server_spki_sha256='sha256:'||repeat('ab',32),carrier_server_certificate_chain_pem='pem',tls_spki_sha256=decode(repeat('ab',32),'hex') WHERE id IN ($1,$2)`, f.edge, own)
	ownDomain := "cabin." + f.one(`SELECT hostname FROM paperboat.workspace_domains WHERE account_id=$1 AND owner_team_id IS NULL AND purpose='tunnels' LIMIT 1`, f.lisa)
	serve := func(what string, nodes ...string) {
		t.Helper()
		for _, node := range []string{f.edge, own} {
			if got := f.one(`SELECT paperboat.node_workspace_edge_eligible($1,$2,NULL)::text`, node, f.lisa); (got == "true") != slices.Contains(nodes, node) {
				t.Errorf("%s: node %s serves Lisa: %s", what, node, got)
			}
		}
		pair, err := f.service.EdgePair(ctx, f.lisa, Scope{})
		if err != nil || pair.Primary.ID != "cabin" || pair.Primary.Status != "ready" || pair.Fallback != nil {
			t.Errorf("%s: her pair is %+v %v", what, pair, err)
		}
		if got, err := f.service.OwnTunnelRegions(ctx, f.lisa, Scope{}, "example.test"); err != nil || len(got.Regions) != 1 || !got.Regions[0].Online || got.Regions[0].Hostname != ownDomain || got.DefaultHostname != ownDomain {
			t.Errorf("%s: her addresses are %+v %v, want %s", what, got, err, ownDomain)
		}
	}
	serve("both", f.edge, own)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '1 hour' WHERE id=$1`, own)
	serve("her own is down", f.edge, own)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()+interval '10 minutes' WHERE id=$1`, own)
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()-interval '1 hour' WHERE id=$1`, f.edge)
	serve("the shared one is down", f.edge, own)
	f.serves(f.server, "93.184.216.35")

	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	f.places(f.edge, map[Scope]string{bob: "none", lisa: "cabin"})
	if regions, err := f.service.ListRegions(ctx, f.bob, Scope{}); err != nil || len(regions) != 1 || regions[0].ID != "eu" || regions[0].Machines != 0 {
		t.Errorf("Bob's region without the node: %+v %v", regions, err)
	}
	if v, err := f.service.GetServer(ctx, f.lisa, Scope{}, f.server, false); err != nil || v.ID != "cabin-2" || v.Region != "cabin" || f.holds(f.lisa) != "1" {
		t.Errorf("Lisa's node after Bob left: %+v %v", v, err)
	}
}

// lisasTeam is a team of Lisa's with a region lab, and somebody else in it as role.
func (f *sharedFixture) lisasTeam(role string) (Scope, string) {
	f.t.Helper()
	team, other := "team-"+strings.ToLower(f.stamp[:8]), f.user(role)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Lisas team',1)`, team, f.lisa)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,$4,true)`, team, f.lisa, other, role)
	f.t.Cleanup(func() {
		for _, table := range []string{"selfhost_server_accounts", "workspace_edge_wakes", "selfhost_regions"} {
			f.exec(`DELETE FROM paperboat.`+table+` WHERE scope_id=$1`, team)
		}
		f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		f.exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	scope := Scope{Kind: "team", ID: team}
	f.regionFor(f.lisa, scope, "lab")
	return scope, other
}

// A team that somebody is not in has the shared node in a region called like one of theirs. That claims none of their numbers on the
// node, so nobody can find out about the team by asking for numbers.
func TestATeamOfOthersClaimsNothingForAPerson(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	team, _ := f.lisasTeam("member")
	f.regionFor(f.lisa, team, "cabin")
	if _, err := f.use(f.lisa, team, f.code(), "cabin"); err != nil {
		t.Fatal(err)
	}
	// Carol has the node in region office, and one of her own in region cabin.
	f.share(f.carol)
	f.regionFor(f.carol, Scope{}, "cabin")
	if err := f.join(newServer(t, "cabin"), f.line(f.carol, "cabin", "1")); err != nil {
		t.Fatal(err)
	}
	own := f.one(`SELECT server_id FROM paperboat.selfhost_servers WHERE scope_id=$1`, f.carol)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, own) })
	f.serves(own, "93.184.216.36")
	if _, err := f.service.SetEdgePair(ctx, f.carol, Scope{}, "self_hosted", "cabin", "office"); err != nil {
		t.Fatal(err)
	}
	if err := f.tunnel(f.carol, "carols", 21001); err != nil {
		t.Fatal(err)
	}
	if region, held := f.one(`SELECT entry_region FROM paperboat.tunnels WHERE account_id=$1`, f.carol), f.holds(f.carol); region != "cabin" || held != "0" {
		t.Errorf("a tunnel in %s holds %s numbers on a node that is in office", region, held)
	}
	f.useOwnRegion(f.bob)
	if err := f.tunnel(f.bob, "bobs", 21001); err != nil {
		t.Errorf("Bob is refused a number that is free on his node: %v", err)
	}
}

// Lisa has the node herself and through her team, in two regions. When she stops having it herself, her personal workspace no longer
// uses it (the team keeps it in its own region); when she has it herself again, her personal workspace uses it in her own region again.
func TestANodeStaysThroughATeam(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	team, _ := f.lisasTeam("member")
	f.share(f.lisa)
	if _, err := f.use(f.lisa, team, f.code(), "lab"); err != nil {
		t.Fatal(err)
	}
	f.useOwnRegion(f.lisa)
	if err := f.tunnel(f.lisa, "web", 21002); err != nil {
		t.Fatal(err)
	}
	served := func(what, region string) {
		t.Helper()
		got := f.one(`SELECT concat_ws(' ',t.entry_region,array_to_string(s.regions,','),
 paperboat.edge_entry_v1(n.id,t.account_id,NULL,t.entry_region)=ANY(paperboat.node_entries_v1(n.id))) FROM paperboat.tunnels t JOIN paperboat.workspace_edge_sets s ON s.scope_id=t.account_id,paperboat.control_tunnel_nodes n WHERE t.account_id=$1 AND n.id=$2`, f.lisa, f.edge)
		if want := region + " " + region + " t"; got != want || f.holds(f.lisa) != "1" || !f.mayUse(f.lisa, "tunnel") {
			t.Errorf("%s: tunnel, pair and served are %q, want %q; %s numbers; may use it: %v", what, got, want, f.holds(f.lisa), f.mayUse(f.lisa, "tunnel"))
		}
	}
	served("herself", "cabin")
	if err := f.service.RemoveServer(ctx, f.lisa, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	if f.mayUse(f.lisa, "tunnel") || f.holds(f.lisa) != "0" {
		t.Errorf("after leaving herself: personal workspace may use team's node=%v holds=%s, want false and 0", f.mayUse(f.lisa, "tunnel"), f.holds(f.lisa))
	}
	if usable := f.one(`SELECT paperboat.selfhost_node_usable_v1(id,'team',$2)::text FROM paperboat.selfhost_installations WHERE node_id=$1`, f.edge, team.ID); usable != "true" {
		t.Errorf("team lost the node when Lisa left it herself")
	}
	f.share(f.lisa)
	if err := f.tunnel(f.lisa, "web-again", 21003); err != nil {
		t.Fatal(err)
	}
	if got := f.one(`SELECT paperboat.node_region_v1($1,'account',$2)`, f.edge, f.lisa); got != "cabin" || !f.mayUse(f.lisa, "tunnel") {
		t.Errorf("herself again: region=%q mayUse=%v, want cabin and true", got, f.mayUse(f.lisa, "tunnel"))
	}
}

// Whoever made a code loses the right to give it while somebody uses it: the code does not work.
func TestACodeWorksOnlyWhileItsMakerMayGiveIt(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	team, admin := f.lisasTeam("admin")
	if _, err := f.use(f.lisa, team, f.code(), "lab"); err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string][3]string{
		"disabled":       {`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, `UPDATE paperboat.users SET status='active' WHERE id=$1`, admin},
		"no admin":       {`UPDATE paperboat.team_members SET role='member' WHERE account_id=$1`, `UPDATE paperboat.team_members SET role='admin' WHERE account_id=$1`, admin},
		"team suspended": {`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, `UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team.ID},
	} {
		made, err := f.service.CreateShareCode(ctx, admin, team, f.server)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := f.store.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, change[0], change[2]); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := f.use(f.carol, Scope{}, made.Code, "office")
			done <- err
		}()
		select { // it waits for the change
		case err = <-done:
			_ = tx.Rollback()
			t.Fatalf("%s: the code was used while the change was on its way: %v", what, err)
		case <-time.After(time.Second):
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err = <-done; !errors.Is(err, ErrShareCode) {
			t.Errorf("%s: %v", what, err)
		}
		f.exec(change[1], change[2])
	}
}
