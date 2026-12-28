package bandwidth

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// setFlowClock pins the flow log's clock; the returned func moves it.
func setFlowClock(t *testing.T, at time.Time) func(time.Duration) {
	t.Helper()
	old := flowClock
	t.Cleanup(func() { flowClock = old })
	now := at
	flowClock = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

// echoConn completes every read and write in full.
type echoConn struct {
	net.Conn
	revoked bool
}

func (echoConn) Read(p []byte) (int, error)  { return len(p), nil }
func (echoConn) Write(p []byte) (int, error) { return len(p), nil }
func (echoConn) Close() error                { return nil }
func (c echoConn) Revoked() bool             { return c.revoked }

var minuteStart = time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)

// carried is a peer whose next up and down bytes a relay node carried; everything else went directly.
type carried struct {
	node     string
	up, down int64
}

func (c *carried) Relayed(upload bool, n int64) map[string]int64 {
	left := &c.down
	if upload {
		left = &c.up
	}
	claimed := min(n, *left)
	*left -= claimed
	if claimed == 0 {
		return nil
	}
	return map[string]int64{c.node: claimed}
}
func (c *carried) LastRelay() (string, bool) { return c.node, c.node != "" }

var (
	directly = &carried{}
	relay    = &carried{node: "node_1"}
)

// add counts bytes that are already attributed to path.
func (r *Recorder) add(binding Binding, path Path, n int64, upload bool, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addLocked(binding, path, n, upload, now)
}

func pending(t *testing.T, r *Recorder) ([]nativeflow.Flow, int64, uint64) {
	t.Helper()
	return r.flowsPending(nativeflow.MaxFlows)
}

// A stream's flow carries its own cumulative bytes, peer, target and last path, and ends closed with a random id.
func TestFlowOpenCloseBytes(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(10*time.Second))
	r := newTestRecorder(t, &testSink{})
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "ssh", PeerEndpointID: "ep_1", Target: "root"}, relay)
	_, _ = conn.Read(make([]byte, 7))
	_, _ = conn.Write(make([]byte, 5))
	advance(2 * time.Minute) // crosses a minute: not coalesced, final at once
	_ = conn.Close()
	_ = conn.Close()
	flows, dropped, _ := pending(t, r)
	if len(flows) != 1 || dropped != 0 {
		t.Fatalf("flows %+v dropped %d, want one", flows, dropped)
	}
	f := flows[0]
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(f.ID) || f.Outcome != "allowed" || f.Consumer != "ssh" || f.Target != "root" || f.AccessSessionID != "as_1" || f.PeerAccountID != "" || f.PeerEndpointID != "ep_1" {
		t.Fatalf("flow identity %+v", f)
	}
	if f.Mode != "relay" || f.NodeID != "node_1" || f.UploadBytes != 7 || f.DownloadBytes != 5 || f.Count != 1 || f.EndedAt == nil || f.CloseReason != "closed" || !f.StartedAt.Equal(minuteStart.Add(10*time.Second)) {
		t.Fatalf("flow %+v", f)
	}
}

// A stream the host admitted from its own rules names the peer account, as its usage does, and no access session.
func TestFlowHostRulesStreamNamesPeerAccount(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	_ = r.Wrap(echoConn{}, Binding{AccessSessionID: "machine_self", StreamID: "s", Consumer: "exec", PeerAccountID: "acct_1"}, relay)
	if flows, _, _ := pending(t, r); len(flows) != 0 {
		t.Fatalf("a connection that may still be a short one was sent: %+v", flows)
	}
	advance(shortFlow)
	flows, _, _ := pending(t, r)
	if len(flows) != 1 || flows[0].PeerAccountID != "acct_1" || flows[0].AccessSessionID != "" || flows[0].EndedAt != nil || flows[0].Mode != "relay" {
		t.Fatalf("flows %+v", flows)
	}
}

func TestFlowEndsRevokedAndWithItsSession(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	revoked := r.Wrap(echoConn{revoked: true}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal"}, relay)
	session, end := context.WithCancel(context.Background())
	orphan := r.Wrap(echoConn{}, Binding{AccessSessionID: "b", StreamID: "s", Consumer: "terminal", Session: session}, relay)
	_ = r.Wrap(echoConn{revoked: true}, Binding{AccessSessionID: "c", StreamID: "s", Consumer: "terminal", Session: session}, relay)
	advance(time.Minute)
	_ = revoked.Close()
	end() // the native session closed; the handler never closed its stream
	deadline := time.Now().Add(5 * time.Second)
	for {
		flows, _, _ := pending(t, r)
		reasons := map[string]string{}
		for _, f := range flows {
			reasons[f.AccessSessionID] = f.CloseReason
		}
		if reasons["a"] == "revoked" && reasons["b"] == "closed" && reasons["c"] == "revoked" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("close reasons %v, want a and c revoked, b closed", reasons)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = orphan.Close()
}

// Identical short connections of one hour share a row: who, from which device, in which workspace, to what. Their
// access sessions differ (every command has its own). The row is sent at once, grows, and is final after the hour.
func TestFlowIdenticalShortConnectionsShareARow(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	b := Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "exec", SessionAccountID: "acct", PeerEndpointID: "ep", Workspace: "personal"}
	short := func(b Binding, n int) {
		c := r.Wrap(echoConn{}, b, relay)
		_, _ = c.Write(make([]byte, n))
		advance(time.Second)
		_ = c.Close()
		_ = c.Close()
	}
	for i := range 3 {
		b.AccessSessionID = "as_" + string(rune('1'+i))
		short(b, 10)
		advance(5 * time.Minute)
	}
	for _, other := range []Binding{
		{Workspace: "team_1"}, {PeerEndpointID: "ep_2"}, {SessionAccountID: "acct_2"}, {Target: "root", Consumer: "ssh"},
	} {
		d := b
		d.Workspace, d.PeerEndpointID, d.SessionAccountID = cmp.Or(other.Workspace, b.Workspace), cmp.Or(other.PeerEndpointID, b.PeerEndpointID), cmp.Or(other.SessionAccountID, b.SessionAccountID)
		d.Target, d.Consumer = other.Target, cmp.Or(other.Consumer, b.Consumer)
		short(d, 1)
	}
	flows, _, token := pending(t, r)
	if len(flows) != 5 {
		t.Fatalf("flows %+v, want one row of three and four others", flows)
	}
	first := flows[0]
	if first.Count != 3 || first.DownloadBytes != 30 || !first.Growing || first.EndedAt == nil || first.AccessSessionID != "as_1" || !first.StartedAt.Equal(minuteStart.Add(5*time.Second)) || !first.LastSeen.Equal(minuteStart.Add(5*time.Second+10*time.Minute+3*time.Second)) {
		t.Fatalf("row %+v", first)
	}
	r.flowsAck(token, nil)
	if r.flowsDirty() {
		t.Fatal("an unchanged growing row is pending")
	}
	short(b, 2)
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].ID != first.ID || flows[0].Count != 4 || flows[0].DownloadBytes != 32 {
		t.Fatalf("grown row %+v", flows)
	}
	r.flowsAck(token, nil)
	advance(flowSpan)
	flows, _, token = pending(t, r)
	if len(flows) != 5 || slices.ContainsFunc(flows, func(f nativeflow.Flow) bool { return f.Growing || f.EndedAt == nil }) {
		t.Fatalf("after the hour every row is final: %+v", flows)
	}
	r.flowsAck(token, nil)
	if flows, _, _ := pending(t, r); len(flows) != 0 || len(r.flows.entries) != 0 || len(r.flows.buckets) != 0 {
		t.Fatalf("delivered rows kept: %+v", flows)
	}
}

// An open flow is sent once it is too long to be a short one, then when it changes; once the server holds its row it
// never merges into another.
func TestFlowOpenFlowResentOnlyWhenChanged(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	c := r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal"}, relay)
	advance(shortFlow)
	flows, _, token := pending(t, r)
	if len(flows) != 1 || flows[0].EndedAt != nil || flows[0].Growing {
		t.Fatalf("open flow %+v", flows)
	}
	r.flowsAck(token, nil)
	if r.flowsDirty() {
		t.Fatal("an unchanged open flow is pending")
	}
	_, _ = c.Write(make([]byte, 3))
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].DownloadBytes != 3 {
		t.Fatalf("changed open flow %+v", flows)
	}
	r.flowsAck(token, nil)
	_ = c.Close()
	if flows, _, _ = pending(t, r); len(flows) != 1 || flows[0].EndedAt == nil || flows[0].Count != 1 || flows[0].Growing {
		t.Fatalf("ended flow %+v, want final at once", flows)
	}
}

// Every connection of one exit node session, open or ended, joins one row that names no destination and no port.
// Two exit access sessions produce two rows.
func TestFlowExitNodeIsOneRowWithoutDestination(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	exit := func(access, target string) net.Conn {
		return r.Wrap(echoConn{}, Binding{AccessSessionID: access, StreamID: "s", Consumer: "private_tcp", Target: target, Exit: true, SessionAccountID: "acct", PeerEndpointID: "ep", Workspace: "personal"}, relay)
	}
	a, b := exit("as_exit", "site.example.test:443"), exit("as_exit", "22")
	_, _ = a.Write(make([]byte, 10))
	_, _ = b.Write(make([]byte, 5))
	advance(2 * time.Minute)
	flows, _, token := pending(t, r)
	if len(flows) != 1 || flows[0].Consumer != nativeflow.ExitNode || flows[0].Target != "" || flows[0].Count != 2 || flows[0].DownloadBytes != 15 || flows[0].EndedAt != nil || !flows[0].Growing {
		t.Fatalf("open exit row %+v", flows)
	}
	r.flowsAck(token, nil)
	_ = a.Close()
	_ = b.Close()
	_ = b.Close()
	c := exit("as_exit", "other.example.test:80")
	_, _ = c.Write(make([]byte, 1))
	_ = c.Close()
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].Count != 3 || flows[0].DownloadBytes != 16 || flows[0].EndedAt == nil || !flows[0].Growing {
		t.Fatalf("idle exit row %+v", flows)
	}
	r.flowsAck(token, nil)
	// A stream the worker then refused leaves the row and is its own refusal, still without a destination.
	d := exit("as_exit", "mail.example.test:25")
	MarkDenied(d, "unavailable")
	_ = d.Close()
	// A second access session of the same person and device gets its own exit row.
	other := exit("as_exit_2", "second.example.test:443")
	_ = other.Close()
	advance(flowSpan)
	flows, _, _ = pending(t, r)
	if len(flows) != 3 {
		t.Fatalf("flows %+v, want two allowed exit rows and one denied", flows)
	}
	var allowedCounts []int
	var deniedCount int
	for _, f := range flows {
		if f.Consumer != nativeflow.ExitNode || f.Target != "" || f.Growing {
			t.Fatalf("exit row %+v", f)
		}
		if f.Outcome == "allowed" {
			allowedCounts = append(allowedCounts, f.Count)
		} else if f.Outcome == "denied" {
			deniedCount += f.Count
		}
	}
	slices.Sort(allowedCounts)
	if !slices.Equal(allowedCounts, []int{1, 3}) || deniedCount != 1 {
		t.Fatalf("exit rows allowed=%v denied=%d, want [1 3] and 1", allowedCounts, deniedCount)
	}
	raw, _ := json.Marshal(r.flowsExport())
	if strings.Contains(string(raw), "example.test") {
		t.Fatalf("a destination was kept: %s", raw)
	}
}

// Reading what a terminals list shows is no connection; the console's machine channel is one only once it is used.
func TestFlowNotAConnectionIsNotLogged(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	details := r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal_details"}, relay)
	_ = details.Close()
	r.Denied("acct", "ep", "terminal_details", "", "scope", directly)
	browser := Binding{AccessSessionID: "att_1", StreamID: "att_1", Consumer: "machine", SessionAccountID: "acct", Quiet: true}
	looked := r.Wrap(echoConn{}, browser, Edge{})
	_, _ = looked.Write(make([]byte, 100))
	advance(shortFlow)
	if flows, _, _ := pending(t, r); len(flows) != 0 || len(r.flowsExport().Flows) != 0 {
		t.Fatalf("flows %+v, want none", flows)
	}
	_ = looked.Close()
	if len(r.flows.entries) != 0 {
		t.Fatalf("an unused channel kept its row: %d", len(r.flows.entries))
	}
	used := r.Wrap(echoConn{}, browser, Edge{})
	_, _ = used.Write(make([]byte, 7))
	Used(wrapperConn{used})
	_ = used.Close()
	flows, _, _ := pending(t, r)
	if len(flows) != 1 || flows[0].Consumer != nativeflow.Files || flows[0].Mode != "edge" || flows[0].DownloadBytes != 7 {
		t.Fatalf("used channel %+v", flows)
	}
}

// Identical refusals share a row with a count; another target keeps its own, and a peer that varies its target
// cannot fill the table.
func TestFlowRefusalsKeepTheirTarget(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	r.Denied("acct", "ep", "ssh", "admin", "login_not_allowed", directly)
	r.Denied("acct", "ep", "exit_node", "site.example.test:443", "scope", directly)
	r.Denied("acct", "ep", "no_such_consumer", "", "header_invalid", directly)
	r.Denied("acct", "ep", "health_probe", "", "header_invalid", directly)
	flows, _, token := pending(t, r)
	got := map[string]int{}
	for _, f := range flows {
		if f.Outcome != "denied" || f.EndedAt == nil || !f.Growing || f.Mode != "direct" || f.PeerAccountID != "acct" || f.PeerEndpointID != "ep" {
			t.Fatalf("denied flow %+v", f)
		}
		got[f.Consumer+" "+f.Target] = f.Count
	}
	if want := map[string]int{"ssh root": 2, "ssh admin": 1, "exit_node ": 1, "unknown ": 1}; !maps.Equal(got, want) {
		t.Fatalf("refusals %v, want %v", got, want)
	}
	r.flowsAck(token, nil)
	advance(deniedSpan)
	if flows, _, _ = pending(t, r); len(flows) != 4 || flows[0].Growing {
		t.Fatalf("after the span the rows are final: %+v", flows)
	}
	for i := range maxDeniedTargets + 3 {
		r.Denied("acct", "ep", "ssh", fmt.Sprintf("user%d", i), "login_not_allowed", directly)
	}
	unnamed := 0
	for key, e := range r.flows.buckets {
		if key.consumer == "ssh" && key.target == "" {
			unnamed = e.flow.Count
		}
	}
	if len(r.flows.buckets) > maxDeniedTargets+8 || unnamed < 3 {
		t.Fatalf("%d buckets, %d refusals without a target", len(r.flows.buckets), unnamed)
	}
}

func TestFlowCapsCountDropped(t *testing.T) {
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	for range maxAllowedFlows {
		_ = r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal"}, relay)
	}
	over := r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal"}, relay)
	if n, err := over.Write(make([]byte, 4)); n != 4 || err != nil || over.(*meteredConn).flow != nil {
		t.Fatalf("over-cap stream: %d %v, flow %v", n, err, over.(*meteredConn).flow)
	}
	_ = over.Close()
	for i := range maxDeniedBuckets + 1 {
		r.Denied("acct", string(rune('a'+i%26))+time.Duration(i).String(), "ssh", "", "scope", directly)
	}
	flows, dropped, token := r.flowsPending(nativeflow.MaxFlows)
	if dropped != 2 || len(flows) != nativeflow.MaxFlows {
		t.Fatalf("dropped %d, %d flows; want 2 dropped and a full batch", dropped, len(flows))
	}
	r.flowsAck(token, nil)
	if _, dropped, _ := r.flowsPending(nativeflow.MaxFlows); dropped != 0 {
		t.Fatalf("dropped %d after an accepted batch, want 0", dropped)
	}
}

// The server's rejected indices leave the table; a stale receipt changes nothing.
func TestFlowReceiptDropsRejected(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	for _, reason := range []string{"credential", "scope", "unavailable"} {
		r.Denied("acct", "ep", "exec", "", reason, directly)
	}
	advance(time.Minute)
	flows, _, token := pending(t, r)
	if len(flows) != 3 {
		t.Fatalf("flows %+v", flows)
	}
	r.flowsAck(token-1, []int{0, 1, 2}) // stale
	if again, _, _ := pending(t, r); len(again) != 3 {
		t.Fatalf("a stale receipt changed the table: %+v", again)
	}
	_, _, token = pending(t, r)
	r.flowsAck(token, []int{1, 7})
	if again, _, _ := pending(t, r); len(again) != 0 {
		t.Fatalf("delivered and rejected flows still pending: %+v", again)
	}
}

// Without a receipt (a failed POST) every flow stays for the next try.
func TestFlowNoReceiptKeepsFlows(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.Denied("acct", "ep", "exec", "", "scope", directly)
	advance(time.Minute)
	first, _, _ := pending(t, r)
	second, _, _ := pending(t, r)
	if len(first) != 1 || len(second) != 1 || first[0].ID != second[0].ID {
		t.Fatalf("retry lost the flow: %+v then %+v", first, second)
	}
}

// Ended flows that never got through within the delivery window (by last_seen) count as dropped.
func TestFlowExpiresAfterDeliveryWindow(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.Denied("acct", "ep", "exec", "", "scope", directly)
	advance(retention + 2*time.Minute)
	if flows, dropped, _ := pending(t, r); len(flows) != 0 || dropped != 1 {
		t.Fatalf("flows %+v dropped %d, want expired into dropped", flows, dropped)
	}
}

// The persisted log round-trips; a flow still open when the process ended is ended at its last_seen, host_restarted.
func TestFlowPersistenceRoundTripEndsOpenFlows(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	c := r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "file_transfer", PeerEndpointID: "ep"}, relay)
	_, _ = c.Read(make([]byte, 9))
	r.Denied("acct", "ep", "exec", "", "scope", directly)
	r.flows.dropped = 4
	lastSeen := minuteStart
	advance(10 * time.Minute)
	raw, err := json.Marshal(r.flowsExport())
	if err != nil {
		t.Fatal(err)
	}
	var state flowState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state.Flows = append(state.Flows, nativeflow.Flow{ID: "x", Outcome: "maybe", Count: 2}) // not a row this log wrote
	reopened := newTestRecorder(t, &testSink{})
	reopened.flowsImport(state)
	flows, dropped, _ := pending(t, reopened)
	if len(flows) != 2 || dropped != 6 {
		t.Fatalf("imported %+v dropped %d, want 2 flows and 4+2 dropped", flows, dropped)
	}
	for _, f := range flows {
		if f.Outcome != "allowed" {
			continue
		}
		if f.CloseReason != "host_restarted" || f.EndedAt == nil || !f.EndedAt.Equal(lastSeen) || f.UploadBytes != 9 || f.PeerEndpointID != "ep" {
			t.Fatalf("restarted flow %+v", f)
		}
	}
}

type wrapperConn struct{ net.Conn }

func (w wrapperConn) NetConn() net.Conn { return w.Conn }

// A stream refused after it was wrapped keeps its one flow, now denied with the reason, and coalesces with identical
// refusals; a conn that is not metered reports false.
func TestFlowMarkDeniedTurnsTheSameFlow(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	if MarkDenied(echoConn{}, "login_not_allowed") || MarkDenied(nil, "scope") {
		t.Fatal("MarkDenied on a conn that is not metered reported true")
	}
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "root"}, relay)
	_, _ = conn.Write(make([]byte, 9))
	if !MarkDenied(wrapperConn{conn}, "login_not_allowed") || !MarkDenied(conn, "login_not_allowed") {
		t.Fatal("MarkDenied on a metered conn reported false")
	}
	if f := conn.(*meteredConn).flow.flow; f.EndedAt == nil || f.Outcome != "denied" {
		t.Fatalf("a refused stream's flow stays open: %+v", f)
	}
	_, _ = conn.Write(make([]byte, 4)) // the refusal message: after the decision, not in the row
	_ = conn.Close()
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	if r.flows.allowed != 0 || r.flows.denied != 1 {
		t.Fatalf("table counts allowed %d denied %d, want 0 and 1", r.flows.allowed, r.flows.denied)
	}
	advance(time.Minute)
	flows, _, _ := pending(t, r)
	if len(flows) != 1 {
		t.Fatalf("flows %+v, want one denied row", flows)
	}
	f := flows[0]
	if f.Outcome != "denied" || f.Reason != "login_not_allowed" || f.Count != 2 || f.Target != "root" || f.DownloadBytes != 9 || f.PeerAccountID != "acct" || f.EndedAt == nil {
		t.Fatalf("denied flow %+v", f)
	}
}

// An online stream's flow carries no peer account (its access session attributes it); refused, it names the account
// the session proved, so the server can file it in the peer's workspace.
func TestFlowMarkDeniedNamesTheSessionAccount(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	online := Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "ssh", SessionAccountID: "acct", PeerEndpointID: "ep"}
	conn := r.Wrap(echoConn{}, online, relay)
	if f := conn.(*meteredConn).flow.flow; f.PeerAccountID != "" || f.AccessSessionID != "as_1" {
		t.Fatalf("allowed online flow %+v", f)
	}
	MarkDenied(conn, "login_not_allowed")
	_ = conn.Close()
	// Already offered as open allowed: the same row turns denied and names the account too.
	offered := r.Wrap(echoConn{}, online, relay)
	advance(shortFlow)
	pending(t, r)
	MarkDenied(offered, "scope")
	_ = offered.Close()
	advance(time.Minute)
	flows, _, _ := pending(t, r)
	named, allowed := 0, 0
	for _, f := range flows {
		if f.Outcome == "allowed" {
			allowed++
		}
		if f.Outcome == "denied" && f.PeerAccountID == "acct" {
			named++
		}
	}
	if named != 2 || allowed != 0 {
		t.Fatalf("refused flows %+v, want two denied rows naming acct and no allowed row", flows)
	}
}

// Dropped above the server's per-batch limit is sent in parts: a batch carries at most MaxDropped and the receipt
// takes only what was sent; a persisted count is bounded the same way.
func TestFlowDroppedClampedToTheServerLimit(t *testing.T) {
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.flows.dropped = nativeflow.MaxDropped + 5
	_, dropped, token := pending(t, r)
	if dropped != nativeflow.MaxDropped {
		t.Fatalf("batch dropped %d, want %d", dropped, nativeflow.MaxDropped)
	}
	r.flowsAck(token, nil)
	if _, dropped, _ := pending(t, r); dropped != 5 {
		t.Fatalf("left %d, want 5", dropped)
	}
	fresh := newTestRecorder(t, &testSink{})
	fresh.flowsImport(flowState{Dropped: 1 << 62})
	if fresh.flows.dropped != nativeflow.MaxDropped {
		t.Fatalf("imported dropped %d", fresh.flows.dropped)
	}
}

// A persisted file's row counts are bounded like a batch's: two rows of Count=MaxInt64 never wrap the dropped count
// negative (the server would refuse the batch and the upload would retry it forever), and rows the server would
// refuse (negative bytes, a target that is too long or not printable) are dropped, not kept.
func TestFlowsImportBoundsRowCountsAndDropsRowsTheServerRefuses(t *testing.T) {
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	now := minuteStart
	row := func(id, target string, up int64) nativeflow.Flow {
		return nativeflow.Flow{ID: id, Outcome: "allowed", Consumer: "private_tcp", Mode: "direct", StartedAt: now, LastSeen: now, Target: target, UploadBytes: up, Count: math.MaxInt}
	}
	r.flowsImport(flowState{Flows: []nativeflow.Flow{
		row("a", "", -1), row("b", strings.Repeat("x", nativeflow.MaxTarget+1), 0), row("c", "bad\x00target", 0), row("d", "", 0),
	}})
	if r.flows.dropped < 0 || r.flows.dropped != 3*nativeflow.MaxDropped {
		t.Fatalf("dropped = %d, want 3 rows of %d", r.flows.dropped, nativeflow.MaxDropped)
	}
	if len(r.flows.entries) != 1 {
		t.Fatalf("kept %d rows, want only the valid one", len(r.flows.entries))
	}
	for e := range r.flows.entries {
		if e.flow.Count != nativeflow.MaxDropped {
			t.Fatalf("kept row count = %d, want it clamped to %d", e.flow.Count, nativeflow.MaxDropped)
		}
	}
	r.flows.dropped = math.MaxInt64 - 1
	r.addDroppedLocked(5)
	if r.flows.dropped != math.MaxInt64 {
		t.Fatalf("saturating add gave %d", r.flows.dropped)
	}
}

// A stream refused after its open row was handed out turns that same row denied and leaves no allowed row (also for a
// single exit stream); an unknown reason is logged as unavailable.
func TestFlowMarkDeniedAfterOfferedTurnsSameRowDenied(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "private_tcp", PeerEndpointID: "ep", Target: "5432"}, relay)
	_, _ = conn.Read(make([]byte, 3))
	advance(shortFlow)
	flows, _, token := pending(t, r)
	if len(flows) != 1 || flows[0].EndedAt != nil {
		t.Fatalf("open flows %+v", flows)
	}
	offeredID := flows[0].ID
	r.flowsAck(token, nil)
	if !MarkDenied(conn, "not-a-reason") {
		t.Fatal("MarkDenied reported false")
	}
	_ = conn.Close()
	advance(time.Minute)
	flows, _, token = pending(t, r)
	if len(flows) != 1 {
		t.Fatalf("flows %+v, want the offered row turned denied with no allowed row", flows)
	}
	f := flows[0]
	if f.ID != offeredID || f.Outcome != "denied" || f.Reason != "unavailable" || f.Target != "5432" || f.Count != 1 || f.UploadBytes != 3 || f.EndedAt == nil || !f.Growing {
		t.Fatalf("turned denied flow %+v (want id %s growing)", f, offeredID)
	}
	advance(deniedSpan)
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].ID != offeredID || flows[0].Growing {
		t.Fatalf("turned denied flow after deniedSpan %+v, want final", flows)
	}
	r.flowsAck(token, nil)

	// A single offered exit stream turns its own row denied, and a later stream on the same session starts fresh.
	exit := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_exit_one", StreamID: "s", Consumer: "private_tcp", Target: "secret.example.test:443", Exit: true, SessionAccountID: "acct", PeerEndpointID: "ep", Workspace: "personal"}, relay)
	advance(shortFlow)
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].Consumer != nativeflow.ExitNode || flows[0].EndedAt != nil {
		t.Fatalf("open exit flows %+v", flows)
	}
	exitID := flows[0].ID
	r.flowsAck(token, nil)
	if !MarkDenied(exit, "revoked") {
		t.Fatal("MarkDenied on single exit stream reported false")
	}
	_ = exit.Close()
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].ID != exitID || flows[0].Outcome != "denied" || flows[0].Reason != "revoked" || flows[0].Consumer != nativeflow.ExitNode || flows[0].Target != "" || flows[0].PeerAccountID != "acct" || flows[0].EndedAt == nil || !flows[0].Growing {
		t.Fatalf("single exit refused flow %+v (want id %s growing)", flows, exitID)
	}
	advance(deniedSpan)
	flows, _, token = pending(t, r)
	if len(flows) != 1 || flows[0].ID != exitID || flows[0].Growing {
		t.Fatalf("single exit refused flow after deniedSpan %+v, want final", flows)
	}
	r.flowsAck(token, nil)
	next := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_exit_one", StreamID: "s2", Consumer: "private_tcp", Target: "other.example.test:443", Exit: true, SessionAccountID: "acct", PeerEndpointID: "ep", Workspace: "personal"}, relay)
	_ = next.Close()
	advance(flowSpan)
	flows, _, _ = pending(t, r)
	if len(flows) != 1 || flows[0].ID == exitID || flows[0].Outcome != "allowed" || flows[0].Count != 1 {
		t.Fatalf("exit stream after refused one = %+v", flows)
	}
}

// A stream offered as allowed or older than shortFlow, turned denied via MarkDenied, still keeps maxDeniedTargets
// and maxDeniedBuckets and leaves no allowed row; an offered stream keeps its own ID and does not take a denied place.
func TestFlowMarkDeniedKeepsCapsForLongAndOfferedStreams(t *testing.T) {
	noAllowed := func(t *testing.T, r *Recorder) {
		t.Helper()
		for e := range r.flows.entries {
			if e.flow.Outcome == "allowed" {
				t.Fatalf("unexpected allowed row left in table: %+v", e.flow)
			}
		}
	}
	t.Run("long unoffered stream keeps target and bucket caps", func(t *testing.T) {
		advance := setFlowClock(t, minuteStart)
		r := newTestRecorder(t, &testSink{})
		for i := range maxDeniedTargets {
			r.Denied("acct", "ep", "ssh", fmt.Sprintf("user%d", i), "login_not_allowed", directly)
		}
		long := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_long", StreamID: "s", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "user16"}, relay)
		advance(2 * shortFlow)
		if !MarkDenied(long, "login_not_allowed") {
			t.Fatal("MarkDenied reported false")
		}
		_ = long.Close()
		noAllowed(t, r)
		if r.flows.allowed != 0 || r.flows.denied != maxDeniedTargets+1 {
			t.Fatalf("counts allowed=%d denied=%d, want 0 and %d", r.flows.allowed, r.flows.denied, maxDeniedTargets+1)
		}
		if r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "user16", reason: "login_not_allowed"}] != nil {
			t.Fatal("long MarkDenied bypassed maxDeniedTargets")
		}
		unnamed := r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "", reason: "login_not_allowed"}]
		if unnamed == nil || unnamed.flow.Count != 1 {
			t.Fatalf("unnamed refusal bucket = %+v, want count 1", unnamed)
		}
		for i := r.flows.denied; i < maxDeniedBuckets; i++ {
			r.Denied("acct", fmt.Sprintf("cap_%d", i), "ssh", "", "scope", directly)
		}
		over := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_over", StreamID: "s", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep_over", Target: "t"}, relay)
		advance(2 * shortFlow)
		if !MarkDenied(over, "login_not_allowed") {
			t.Fatal("MarkDenied reported false")
		}
		_ = over.Close()
		noAllowed(t, r)
		if r.flows.allowed != 0 || r.flows.denied != maxDeniedBuckets || r.flows.dropped != 1 {
			t.Fatalf("counts allowed=%d denied=%d dropped=%d, want 0, %d, 1", r.flows.allowed, r.flows.denied, r.flows.dropped, maxDeniedBuckets)
		}
	})

	t.Run("offered stream turns denied under its own ID without using a denied place", func(t *testing.T) {
		advance := setFlowClock(t, minuteStart)
		r := newTestRecorder(t, &testSink{})
		for i := range maxDeniedTargets {
			r.Denied("acct", "ep", "ssh", fmt.Sprintf("user%d", i), "login_not_allowed", directly)
		}
		offered := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_off1", StreamID: "s1", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "user16"}, relay)
		offeredID := offered.(*meteredConn).flow.flow.ID
		advance(shortFlow)
		_, _, token := pending(t, r)
		r.flowsAck(token, nil)
		for i := r.flows.denied; i < maxDeniedBuckets; i++ {
			r.Denied("acct", fmt.Sprintf("cap_%d", i), "ssh", "", "scope", directly)
		}
		if !MarkDenied(offered, "login_not_allowed") {
			t.Fatal("MarkDenied reported false")
		}
		_ = offered.Close()
		noAllowed(t, r)
		e1 := offered.(*meteredConn).flow
		if e1.flow.ID != offeredID || e1.flow.Outcome != "denied" || e1.flow.Target != "" || !e1.held {
			t.Fatalf("offered denied entry = %+v (held=%v), want id %s target \"\" held", e1.flow, e1.held, offeredID)
		}
		if r.flows.denied != maxDeniedBuckets || r.flows.allowed != 1 || r.flows.dropped != 0 {
			t.Fatalf("after first offered denial allowed=%d denied=%d dropped=%d, want 1, %d, 0", r.flows.allowed, r.flows.denied, r.flows.dropped, maxDeniedBuckets)
		}

		// A second offered stream meeting the existing unnamed bucket keeps its own ID and does not merge into it.
		offered2 := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_off2", StreamID: "s2", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "user17"}, relay)
		offered2ID := offered2.(*meteredConn).flow.flow.ID
		advance(shortFlow)
		// A batch holds MaxFlows rows and the newer ones started together: send until the open stream has gone out.
		for !offered2.(*meteredConn).flow.offered {
			_, _, token = pending(t, r)
			r.flowsAck(token, nil)
		}
		if !MarkDenied(offered2, "login_not_allowed") {
			t.Fatal("MarkDenied reported false")
		}
		_ = offered2.Close()
		noAllowed(t, r)
		e2 := offered2.(*meteredConn).flow
		if e2.flow.ID != offered2ID || e2.flow.ID == offeredID || e2.flow.Outcome != "denied" || e2.flow.Target != "" || !e2.held || e1.flow.Count != 1 {
			t.Fatalf("second offered denied entry = %+v (e1 count %d), want own id %s target \"\" held", e2.flow, e1.flow.Count, offered2ID)
		}
		if r.flows.denied != maxDeniedBuckets || r.flows.allowed != 2 || r.flows.dropped != 0 {
			t.Fatalf("after second offered denial allowed=%d denied=%d dropped=%d, want 2, %d, 0", r.flows.allowed, r.flows.denied, r.flows.dropped, maxDeniedBuckets)
		}

		// Once expired, acknowledging drains both without corrupting the allowed/denied counts.
		advance(deniedSpan)
		seen := map[string]nativeflow.Flow{}
		for {
			batch, _, tok := pending(t, r)
			if len(batch) == 0 {
				break
			}
			for _, f := range batch {
				if f.Outcome == "allowed" || f.Growing {
					t.Fatalf("unexpected pending flow after deniedSpan: %+v", f)
				}
				seen[f.ID] = f
			}
			r.flowsAck(tok, nil)
		}
		if seen[offeredID].Outcome != "denied" || seen[offeredID].Target != "" || seen[offered2ID].Outcome != "denied" || seen[offered2ID].Target != "" {
			t.Fatalf("delivered offered denials = %+v / %+v", seen[offeredID], seen[offered2ID])
		}
		if r.flows.allowed != 0 || r.flows.denied != 0 {
			t.Fatalf("counts after drain allowed=%d denied=%d, want 0 and 0", r.flows.allowed, r.flows.denied)
		}
	})

	t.Run("long unoffered stream matching an existing bucket merges without dropping", func(t *testing.T) {
		advance := setFlowClock(t, minuteStart)
		r := newTestRecorder(t, &testSink{})
		r.Denied("acct", "ep", "ssh", "user0", "login_not_allowed", directly)
		for i := r.flows.denied; i < maxDeniedBuckets; i++ {
			r.Denied("acct", fmt.Sprintf("cap_%d", i), "ssh", "", "scope", directly)
		}
		match := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_match", StreamID: "s", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "user0"}, relay)
		advance(2 * shortFlow)
		if !MarkDenied(match, "login_not_allowed") {
			t.Fatal("MarkDenied reported false")
		}
		_ = match.Close()
		noAllowed(t, r)
		b := r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "user0", reason: "login_not_allowed"}]
		if b == nil || b.flow.Count != 2 || r.flows.allowed != 0 || r.flows.denied != maxDeniedBuckets || r.flows.dropped != 0 {
			t.Fatalf("merged bucket=%+v allowed=%d denied=%d dropped=%d", b, r.flows.allowed, r.flows.denied, r.flows.dropped)
		}
	})
}

// A row handed out as final takes no new stream in even if the clock steps back before its receipt.
func TestFlowFinalOfferedRowTakesNoMoreAfterClockStepsBack(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	advance(deniedSpan)
	first, _, _ := pending(t, r) // not acked
	if len(first) != 1 || first[0].EndedAt == nil || first[0].Growing {
		t.Fatalf("expected final row, got %+v", first)
	}
	advance(-time.Minute)
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	both, _, _ := pending(t, r)
	if len(both) != 2 {
		t.Fatalf("flows %+v, want the handed-out final row and a fresh one", both)
	}
	for _, f := range both {
		if f.Count != 1 {
			t.Fatalf("final row took another refusal after clock step-back: %+v", both)
		}
	}
}

// The per-peer denied target cap holds when a wrapped stream is refused via MarkDenied, and an expired bucket frees its target's place.
func TestFlowMarkDeniedTargetCapAndExpiredBucket(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	for i := range maxDeniedTargets {
		r.Denied("acct", "ep", "ssh", fmt.Sprintf("user%d", i), "login_not_allowed", directly)
	}
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_cap", StreamID: "s", Consumer: "ssh", PeerAccountID: "acct", PeerEndpointID: "ep", Target: "user16"}, relay)
	if !MarkDenied(conn, "login_not_allowed") {
		t.Fatal("MarkDenied reported false")
	}
	_ = conn.Close()
	if got := r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "user16", reason: "login_not_allowed"}]; got != nil {
		t.Fatalf("MarkDenied bypassed target cap: %+v", got)
	}
	unnamed := r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "", reason: "login_not_allowed"}]
	if unnamed == nil || unnamed.flow.Count != 1 {
		t.Fatalf("unnamed refusal bucket = %+v, want count 1", unnamed)
	}

	// Once the old buckets expire, their targets give up their places even without pending/ack clearing them.
	advance(deniedSpan)
	r.Denied("acct", "ep", "ssh", "fresh", "login_not_allowed", directly)
	fresh := r.flows.buckets[flowBucket{outcome: "denied", account: "acct", endpoint: "ep", consumer: "ssh", target: "fresh", reason: "login_not_allowed"}]
	if fresh == nil || fresh.flow.Target != "fresh" {
		t.Fatalf("expired buckets did not free a target place: %+v", fresh)
	}
}

// A batch that carries only the dropped count (no flows ready) resets it once the server accepts it.
func TestFlowDroppedOnlyBatchAcknowledged(t *testing.T) {
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.flows.dropped = 3
	flows, dropped, token := pending(t, r)
	if len(flows) != 0 || dropped != 3 || !r.flowsDirty() {
		t.Fatalf("flows %+v dropped %d dirty %v", flows, dropped, r.flowsDirty())
	}
	r.flowsAck(token, nil)
	r.flowsAck(token, nil) // a repeated receipt changes nothing
	if _, dropped, _ := pending(t, r); dropped != 0 || r.flowsDirty() {
		t.Fatalf("dropped %d after an accepted dropped-only batch, want 0", dropped)
	}
}
