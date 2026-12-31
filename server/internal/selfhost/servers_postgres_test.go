package selfhost

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const joinAddress = "93.184.216.35:7277"

// newServer is a machine whose pbh was installed by an install line: both roles, in the token's region.
func newServer(t *testing.T, region string) *fakeClaimNode {
	return newFakeClaimNode(t, "as pbh calls it", fakeRelay(region), fakeEdge(region))
}

// region creates a region of the fixture's owner.
func (f *enrollFixture) region(name, id string) {
	f.t.Helper()
	if _, err := f.service.CreateRegion(f.t.Context(), f.owner, Scope{}, name, id); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_servers WHERE scope_id=$1`, f.owner)
		f.exec(`DELETE FROM paperboat.selfhost_regions WHERE scope_id=$1`, f.owner)
	})
}

func (f *enrollFixture) token(id string) (Join, string) {
	f.t.Helper()
	join, token, err := f.service.CreateJoin(f.t.Context(), f.owner, Scope{}, "eu", strings.TrimPrefix(id, "eu-"), "Frankfurt "+id, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return join, token
}

// join is node's pbh using token.
func (f *enrollFixture) join(node *fakeClaimNode, token string) error {
	f.service.DialAddress = func(context.Context, string) (string, error) { return node.server.Listener.Addr().String(), nil }
	f.t.Cleanup(func() { f.forget(node) })
	return f.service.JoinServer(f.t.Context(), token, joinAddress, node.code())
}

func (f *enrollFixture) servers() []Server {
	f.t.Helper()
	list, err := allServers(f.service, f.t.Context(), f.owner, Scope{}, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func wantJoinError(t *testing.T, err error, code string) {
	t.Helper()
	var refused *JoinError
	if !errors.As(err, &refused) || refused.Code != code || refused.Message == "" {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestAnInstallLineAddsOneServer(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	join, token := f.token("eu-1")
	if target, err := f.service.JoinTarget(t.Context(), token); err != nil || target != (JoinTarget{Region: "eu", Name: "Frankfurt eu-1"}) {
		t.Fatalf("where the server goes: %+v %v", target, err)
	}
	if now, err := f.service.GetJoin(t.Context(), f.owner, join.JoinID, false); err != nil || now.ServerID != "" {
		t.Fatalf("before the join: %+v %v", now, err)
	}
	if err := f.join(newServer(t, "eu"), token); err != nil {
		t.Fatal(err)
	}
	list := f.servers()
	if len(list) != 1 {
		t.Fatalf("servers: %+v", list)
	}
	v := list[0]
	if v.ID != "eu-1" || v.Name != "Frankfurt eu-1" || v.Region != "eu" || v.Address != "93.184.216.35" || !v.Paired || !v.Tunnels.On || !v.Relay.On || !v.Ports.Checking || len(v.Ports.Rules) == 0 {
		t.Fatalf("server: %+v", v)
	}
	if now, err := f.service.GetJoin(t.Context(), f.owner, join.JoinID, false); err != nil || now.ServerID != v.ServerID || now.Failure != "" {
		t.Fatalf("after the join: %+v %v", now, err)
	}
	wantJoinError(t, f.join(newServer(t, "eu"), token), "join_used")
	_, err := f.service.JoinTarget(t.Context(), token)
	wantJoinError(t, err, "join_used")
	if len(f.servers()) != 1 {
		t.Fatal("a used token added a second server")
	}
	// The token itself is stored nowhere.
	var kept bool
	if err = f.store.SQL().QueryRowContext(t.Context(), `SELECT bool_or(t::text LIKE '%'||$1||'%') FROM paperboat.selfhost_join_tokens t`, strings.TrimPrefix(token, joinPrefix)).Scan(&kept); err != nil || kept {
		t.Fatalf("the token is stored: %v %v", kept, err)
	}
}

func TestAnInstallLineIsRefusedWithWhatToDo(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	_, err := f.service.JoinTarget(t.Context(), joinPrefix+"nobody-made-this")
	wantJoinError(t, err, "join_unknown")

	_, token := f.token("eu-1")
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()-interval '1 second' WHERE slug='eu-1' AND scope_id=$1`, f.owner)
	node := newServer(t, "eu")
	wantJoinError(t, f.join(node, token), "join_expired")

	_, token = f.token("eu-2")
	if err = f.service.DeleteRegion(t.Context(), f.owner, Scope{}, "eu"); err != nil {
		t.Fatal(err)
	}
	wantJoinError(t, f.join(node, token), "join_region_removed")
	f.region("Europe", "eu")

	// Whoever made it may be locked out, or no longer be an admin of the team, by the time it is used.
	_, token = f.token("eu-3")
	f.exec(`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, f.owner)
	wantJoinError(t, f.join(node, token), "join_not_allowed")
	f.exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, f.owner)
	admin, team := f.user("admin"), "team_"+f.stamp
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.owner)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_regions WHERE scope_id=$1`, team)
		f.exec(`DELETE FROM paperboat.selfhost_join_tokens WHERE scope_id=$1`, team)
		f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1`, team)
		f.exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, admin)
	scope := Scope{Kind: "team", ID: team}
	if _, err = f.service.CreateRegion(t.Context(), admin, scope, "Europe", "eu"); err != nil {
		t.Fatal(err)
	}
	if _, token, err = f.service.CreateJoin(t.Context(), admin, scope, "eu", "1", "Frankfurt", false); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.team_members SET role='member' WHERE team_id=$1 AND account_id=$2`, team, admin)
	wantJoinError(t, f.join(node, token), "join_not_allowed")
	if node.inspects.Load() != 0 || len(f.servers()) != 0 {
		t.Fatalf("a refused line reached the machine %d times and left %d servers", node.inspects.Load(), len(f.servers()))
	}
}

// A closed port 7277 is the usual first failure: pbh and whoever waits in the console are told which port, and the same line works once it
// is open. A line that got as far as one machine is that machine's.
func TestAnInstallLineCanBeTriedAgainByItsOwnMachineOnly(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	join, token := f.token("eu-1")
	node := newServer(t, "eu")
	f.service.DialAddress = func(context.Context, string) (string, error) { return "127.0.0.1:1", nil }
	wantJoinError(t, f.service.JoinServer(t.Context(), token, "93.184.216.35:22", node.code()), "join_refused") // no other port is dialed
	err := f.service.JoinServer(t.Context(), token, joinAddress, node.code())
	wantJoinError(t, err, "join_unreachable")
	if now, getErr := f.service.GetJoin(t.Context(), f.owner, join.JoinID, false); getErr != nil || !strings.Contains(now.Failure, "Open TCP 7277") || now.Failure != err.Error() {
		t.Fatalf("the console sees %+v %v", now, getErr)
	}
	f.service.TrustDocuments = func(context.Context) ([]byte, []byte, error) { return nil, nil, errors.New("not now") }
	if err = f.join(node, token); err == nil {
		t.Fatal("the claim did not stop half way")
	}
	f.service.TrustDocuments = newEnrollFixture(t).service.TrustDocuments
	other := newServer(t, "eu")
	wantJoinError(t, f.join(other, token), "join_used")
	if f.installationCount(other) != 0 {
		t.Fatal("another machine was added with the line")
	}
	if err = f.join(node, token); err != nil {
		t.Fatalf("the machine's own second try: %v", err)
	}
	if list := f.servers(); len(list) != 1 || !list[0].Paired {
		t.Fatalf("servers: %+v", list)
	}
}

func TestServerIDsAreUniqueAndCanChange(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	_, first := f.token("eu-1")
	_, second := f.token("eu-1") // two dialogs at once: whoever is second is told
	if err := f.join(newServer(t, "eu"), first); err != nil {
		t.Fatal(err)
	}
	late := newServer(t, "eu")
	err := f.join(late, second)
	wantJoinError(t, err, "join_refused")
	if !strings.Contains(err.Error(), `"eu-1" already`) || f.installationCount(late) != 0 {
		t.Fatalf("a taken ID: %v", err)
	}
	if _, _, err = f.service.CreateJoin(t.Context(), f.owner, Scope{}, "eu", "1", "Other", false); !errors.Is(err, ErrServerExists) {
		t.Fatalf("a new line for a taken ID: %v", err)
	}
	for _, bad := range [][2]string{{"Fra", "x"}, {"-9", "x"}, {"9-", "x"}, {"", "x"}, {"eu", "x"}, {"eu-9", "x"}, {strings.Repeat("9", 38), "x"}, {"9", " "}, {"9", strings.Repeat("n", 81)}} {
		if _, _, err = f.service.CreateJoin(t.Context(), f.owner, Scope{}, "eu", bad[0], bad[1], false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	server := f.servers()[0]
	name := "Frankfurt main"
	if v, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, server.ServerID, ServerChange{Name: &name}, false); err != nil || v.ID != server.ID || v.Name != name || !v.Tunnels.On || !v.Relay.On {
		t.Fatalf("renamed: %+v %v", v, err)
	}
	stranger := f.user("stranger")
	if _, err = f.service.ChangeServer(t.Context(), stranger, Scope{}, server.ServerID, ServerChange{Name: &name}, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("another account renamed it: %v", err)
	}
	if err = f.service.RemoveServer(t.Context(), stranger, Scope{}, server.ServerID, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("another account removed it: %v", err)
	}
	if err = f.service.RemoveServer(t.Context(), f.owner, Scope{}, server.ServerID, false); err != nil || len(f.servers()) != 0 {
		t.Fatalf("removed: %v, left %+v", err, f.servers())
	}
	if err = f.service.DeleteRegion(t.Context(), f.owner, Scope{}, "eu"); err != nil {
		t.Fatalf("the region is empty now: %v", err)
	}
}

// credential is the runtime credential of a server's tunnel node, which pbh checks in with, and that node.
func (f *enrollFixture) credential(server string) (node, credential string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel'`, server).Scan(&node); err != nil {
		f.t.Fatal(err)
	}
	credential, err := f.service.RuntimeCredential(f.t.Context(), node)
	if err != nil {
		f.t.Fatal(err)
	}
	return node, credential
}

func TestTurningARoleOffMovesItsWorkBeforePbhStopsIt(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	_, token := f.token("eu-1")
	if err := f.join(newServer(t, "eu"), token); err != nil {
		t.Fatal(err)
	}
	server := f.servers()[0].ServerID
	node, credential := f.credential(server)
	run := func() ServerRun {
		t.Helper()
		check, err := f.service.UpdateCheck(t.Context(), credential, nil)
		if err != nil || check.Run == nil {
			t.Fatalf("check-in: %+v %v", check, err)
		}
		return *check.Run
	}
	if got := run(); got != (ServerRun{Tunnels: true, Relay: true}) {
		t.Fatalf("a new server runs %+v; its ports wait for its roles", got)
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now() WHERE id IN (SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1)`, server)
	if run().CheckPorts {
		t.Fatal("the ports are checked before the server's address is known to be reachable")
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_verified_at=now() WHERE id IN (SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1)`, server)
	if !run().CheckPorts {
		t.Fatal("the ports are not checked once both roles are up")
	}
	off, on := false, true
	v, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, server, ServerChange{Tunnels: &off}, false)
	if err != nil || v.Tunnels.On || v.Tunnels.Until == nil || time.Until(*v.Tunnels.Until) > 2*time.Minute || !v.Relay.On || !v.Relay.Ready {
		t.Fatalf("tunnels off: %+v %v", v, err)
	}
	if got := run(); !got.Tunnels || !got.Relay {
		t.Fatalf("while its work moves it runs %+v", got)
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id=$1`, node)
	if got := run(); got.Tunnels || !got.Relay {
		t.Fatalf("after the move it runs %+v", got)
	}
	if v, err = f.service.ChangeServer(t.Context(), f.owner, Scope{}, server, ServerChange{Tunnels: &on}, false); err != nil || !v.Tunnels.On || v.Tunnels.Until != nil {
		t.Fatalf("tunnels on: %+v %v", v, err)
	}
	if state, deadline := f.nodeState(node); state != "registered" || deadline != nil || !run().Tunnels {
		t.Fatalf("turned on again: %s %v %+v", state, deadline, run())
	}
}

func TestServerPortsAreCheckedAtItsOwnAddressOnly(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	_, token := f.token("eu-1")
	if err := f.join(newServer(t, "eu"), token); err != nil {
		t.Fatal(err)
	}
	server := f.servers()[0].ServerID
	_, credential := f.credential(server)
	var mu sync.Mutex
	var dialed []string
	f.service.PortProbeDial = func(_ context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		dialed = append(dialed, network+" "+address)
		if address == "93.184.216.35:7272" {
			return nil, context.DeadlineExceeded
		}
		return nil, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED} // the host answered: nothing listens yet
	}
	states := func(v Server) map[string]string {
		out := map[string]string{}
		for _, rule := range v.Ports.Rules {
			out[rule.Protocol+"/"+rule.Ports] = rule.State
		}
		return out
	}
	v, err := f.service.CheckServerPorts(t.Context(), f.owner, Scope{}, server, false)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(dialed)
	if want := []string{"tcp 93.184.216.35:443", "tcp 93.184.216.35:7272", "tcp 93.184.216.35:7274", "tcp 93.184.216.35:7277", "tcp 93.184.216.35:80",
		"udp 93.184.216.35:443", "udp 93.184.216.35:7273", "udp 93.184.216.35:7274", "udp 93.184.216.35:7275"}; !slices.Equal(dialed, want) {
		t.Fatalf("dialed %v", dialed)
	}
	if got := states(v); got["tcp/443"] != portOpen || got["tcp/7272"] != portClosed || got["tcp/10000-59999"] != "" || !v.Ports.Checking || v.Ports.CheckedAt == nil || v.Ports.Firewall != "" {
		t.Fatalf("after our part: %v %+v", got, v.Ports)
	}
	if err = f.service.ReportPorts(t.Context(), credential, ReportedPorts{TCPRange: portOpen, UDPRange: portClosed, Firewall: "ufw"}); err != nil {
		t.Fatal(err)
	}
	if v, err = f.service.GetServer(t.Context(), f.owner, Scope{}, server, false); err != nil || states(v)["tcp/10000-59999"] != portOpen || states(v)["udp/10000-59999"] != portClosed || v.Ports.Checking || v.Ports.Firewall != "ufw" {
		t.Fatalf("after pbh's part: %+v %v", v.Ports, err)
	}
	before := len(dialed)
	if err = f.service.ReportPorts(t.Context(), credential, ReportedPorts{TCPRange: portClosed}); err != nil {
		t.Fatal(err)
	}
	if v, err = f.service.GetServer(t.Context(), f.owner, Scope{}, server, false); err != nil || states(v)["tcp/10000-59999"] != portOpen || len(dialed) != before {
		t.Fatalf("a report nobody asked for changed %+v or dialed: %v", v.Ports, err)
	}
	if err = f.service.ReportPorts(t.Context(), credential, ReportedPorts{TCPRange: "wide open"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a made-up state: %v", err)
	}
	if err = f.service.ReportPorts(t.Context(), strings.Repeat("x", 43), ReportedPorts{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a made-up credential: %v", err)
	}
}

// The join answers over a real connection, so what pbh sees on a refused claim is the sentence, not a status.
func TestJoinFailureNamesTheMachineThatAnswered(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	_, token := f.token("eu-1")
	node, stranger := newServer(t, "eu"), newServer(t, "eu")
	f.service.DialAddress = func(context.Context, string) (string, error) { return stranger.server.Listener.Addr().String(), nil }
	err := f.service.JoinServer(t.Context(), token, joinAddress, node.code())
	wantJoinError(t, err, "join_refused")
	if !strings.Contains(err.Error(), "Another machine answers") || stranger.inspects.Load() != 0 {
		t.Fatalf("a stranger's certificate: %v", err)
	}
	var calls atomic.Int32
	node.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(http.StatusTeapot) })
	if err = f.join(node, token); err == nil || calls.Load() != 1 {
		t.Fatalf("a broken pbh: %v after %d calls", err, calls.Load())
	}
}

// A node that joins a full region runs a relay only, and its edge serves nobody. A join and an edge switched on that race for the last
// place get it once.
func TestANodeJoinsAFullRegionAsARelay(t *testing.T) {
	f := newEnrollFixture(t)
	f.region("Europe", "eu")
	off, on := false, true
	add := func(id string) (Join, error) {
		join, token := f.token(id)
		return join, f.join(newServer(t, "eu"), token)
	}
	byID := func(id string) Server {
		t.Helper()
		list := f.servers()
		i := slices.IndexFunc(list, func(v Server) bool { return v.ID == id })
		if i < 0 {
			t.Fatalf("no node %s in %+v", id, list)
		}
		return list[i]
	}
	if _, err := add("eu-1"); err != nil {
		t.Fatal(err)
	}
	first := byID("eu-1")
	if _, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, first.ServerID, ServerChange{Tunnels: &off}, false); err != nil {
		t.Fatal(err)
	}
	for i := range edgesPerRegion - 1 {
		if _, err := add(fmt.Sprintf("eu-%d", i+2)); err != nil {
			t.Fatal(err)
		}
	}
	_, token := f.token("eu-last")
	node := newServer(t, "eu")
	switched := make(chan error, 1)
	go func() {
		_, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, first.ServerID, ServerChange{Tunnels: &on}, false)
		switched <- err
	}()
	if err := f.join(node, token); err != nil {
		t.Fatalf("the join: %v", err)
	}
	err, last := <-switched, byID("eu-last")
	if won := byID("eu-1").Tunnels.On; won == last.Tunnels.On || won != (err == nil) || err != nil && !errors.Is(err, ErrLimit) {
		t.Fatalf("both or neither got the last place: switched on %v (%v), joined with an edge %v", won, err, last.Tunnels.On)
	}
	join, err := add("eu-relay")
	if err != nil || join.Notice == "" {
		t.Fatalf("a node for a full region: %q %v", join.Notice, err)
	}
	relay := byID("eu-relay")
	if relay.Tunnels.On || !relay.Relay.On || !relay.Paired {
		t.Fatalf("it runs %+v", relay)
	}
	var edge, state string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT n.id,n.state FROM paperboat.control_tunnel_nodes n JOIN paperboat.selfhost_installations i ON i.node_id=n.id WHERE i.server_id=$1 AND i.capability='tunnel'`, relay.ServerID).Scan(&edge, &state); err != nil || state != "draining" {
		t.Fatalf("its edge is %s: %v", state, err)
	}
	if run, err := f.service.serverRun(t.Context(), edge); err != nil || run == nil || run.Tunnels || !run.Relay {
		t.Fatalf("pbh is told to run %+v: %v", run, err)
	}
	if _, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, relay.ServerID, ServerChange{Tunnels: &on}, false); !errors.Is(err, ErrLimit) {
		t.Fatalf("its edge switched on in a full region: %v", err)
	}
	if _, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, byID("eu-2").ServerID, ServerChange{Tunnels: &off}, false); err != nil {
		t.Fatal(err)
	}
	if now, err := f.service.ChangeServer(t.Context(), f.owner, Scope{}, relay.ServerID, ServerChange{Tunnels: &on}, false); err != nil || !now.Tunnels.On {
		t.Fatalf("its edge switched on once there is room: %+v %v", now.Tunnels, err)
	}
}
