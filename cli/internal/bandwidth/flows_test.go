package bandwidth

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"regexp"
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
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	_ = r.Wrap(echoConn{}, Binding{AccessSessionID: "machine_self", StreamID: "s", Consumer: "exec", PeerAccountID: "acct_1"}, relay)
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

// Short allowed flows of one minute and key share a row, delivered once the minute has passed; another access session
// or a flow sent open never merges.
func TestFlowShortAllowedFlowsCoalesce(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	b := Binding{AccessSessionID: "as_1", StreamID: "inspector_request", Consumer: "inspector", PeerEndpointID: "ep"}
	for range 3 {
		c := r.Wrap(echoConn{}, b, relay)
		_, _ = c.Write(make([]byte, 10))
		_ = c.Close()
	}
	other := b
	other.AccessSessionID = "as_2"
	c := r.Wrap(echoConn{}, other, relay)
	_ = c.Close()
	if flows, _, _ := pending(t, r); len(flows) != 0 {
		t.Fatalf("buckets delivered inside their minute: %+v", flows)
	}
	advance(time.Minute)
	flows, _, token := pending(t, r)
	if len(flows) != 2 {
		t.Fatalf("flows %+v, want two buckets", flows)
	}
	for _, f := range flows {
		want := map[string][2]int64{"as_1": {3, 30}, "as_2": {1, 0}}[f.AccessSessionID]
		if int64(f.Count) != want[0] || f.DownloadBytes != want[1] || f.EndedAt == nil {
			t.Fatalf("bucket %+v, want count %d bytes %d", f, want[0], want[1])
		}
	}
	r.flowsAck(token, nil)
	if flows, _, _ := pending(t, r); len(flows) != 0 || r.flowsDirty() {
		t.Fatalf("delivered buckets still pending: %+v", flows)
	}
}

// An open flow is sent when it changes; once the server holds its row it never merges into a bucket.
func TestFlowOpenFlowResentOnlyWhenChanged(t *testing.T) {
	setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	c := r.Wrap(echoConn{}, Binding{AccessSessionID: "a", StreamID: "s", Consumer: "terminal"}, relay)
	flows, _, token := pending(t, r)
	if len(flows) != 1 || flows[0].EndedAt != nil {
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
	_ = c.Close() // same minute, but its row exists: delivered final under its own id
	if flows, _, _ = pending(t, r); len(flows) != 1 || flows[0].EndedAt == nil || flows[0].Count != 1 {
		t.Fatalf("ended flow %+v, want final at once", flows)
	}
}

// Refusals coalesce on peer, consumer, reason and minute; the target is not in the key and the row keeps it only
// while every refusal named the same one.
func TestFlowDeniedCoalesceWithoutTarget(t *testing.T) {
	advance := setFlowClock(t, minuteStart)
	r := newTestRecorder(t, &testSink{})
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	r.Denied("acct", "ep", "ssh", "admin", "login_not_allowed", directly)
	r.Denied("acct", "ep", "private_tcp", "22", "login_not_allowed", directly)
	r.Denied("acct", "ep", "no_such_consumer", "", "header_invalid", directly)
	r.Denied("acct", "ep", "health_probe", "", "header_invalid", directly)
	advance(time.Minute)
	r.Denied("acct", "ep", "ssh", "root", "login_not_allowed", directly)
	flows, _, _ := pending(t, r)
	if len(flows) != 3 {
		t.Fatalf("flows %+v, want three finished buckets (health_probe unlogged, next minute pending)", flows)
	}
	byConsumer := map[string]nativeflow.Flow{}
	for _, f := range flows {
		byConsumer[f.Consumer] = f
		if f.Outcome != "denied" || f.EndedAt == nil || f.Mode != "direct" || f.PeerAccountID != "acct" || f.PeerEndpointID != "ep" {
			t.Fatalf("denied flow %+v", f)
		}
	}
	if f := byConsumer["ssh"]; f.Count != 3 || f.Target != "" || f.Reason != "login_not_allowed" {
		t.Fatalf("ssh bucket %+v", f)
	}
	if f := byConsumer["private_tcp"]; f.Count != 1 || f.Target != "22" {
		t.Fatalf("private_tcp bucket %+v", f)
	}
	if f := byConsumer["unknown"]; f.Reason != "header_invalid" {
		t.Fatalf("unknown consumer bucket %+v", f)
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

// A stream refused after it was wrapped keeps its one flow, now denied with the reason, and coalesces with other
// refusals of the minute (target left out of the key); a conn that is not metered reports false.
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
	r.Denied("acct", "ep", "ssh", "admin", "login_not_allowed", directly)
	if r.flows.allowed != 0 || r.flows.denied != 1 {
		t.Fatalf("table counts allowed %d denied %d, want 0 and 1", r.flows.allowed, r.flows.denied)
	}
	advance(time.Minute)
	flows, _, _ := pending(t, r)
	if len(flows) != 1 {
		t.Fatalf("flows %+v, want one denied row", flows)
	}
	f := flows[0]
	if f.Outcome != "denied" || f.Reason != "login_not_allowed" || f.Count != 2 || f.Target != "" || f.DownloadBytes != 9 || f.PeerAccountID != "acct" || f.EndedAt == nil {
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
	// Already offered as allowed: the refusal is its own row, named too.
	offered := r.Wrap(echoConn{}, online, relay)
	pending(t, r)
	MarkDenied(offered, "scope")
	_ = offered.Close()
	advance(time.Minute)
	flows, _, _ := pending(t, r)
	named := 0
	for _, f := range flows {
		if f.Outcome == "denied" && f.PeerAccountID == "acct" {
			named++
		}
	}
	if named != 2 {
		t.Fatalf("refused flows %+v, want two denied rows naming acct", flows)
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

// Once the flow went to the server as allowed its row keeps that outcome, so the refusal becomes its own denied row;
// an unknown reason is logged as unavailable.
func TestFlowMarkDeniedAfterOfferedLogsOwnRow(t *testing.T) {
	advance := setFlowClock(t, minuteStart.Add(5*time.Second))
	r := newTestRecorder(t, &testSink{})
	conn := r.Wrap(echoConn{}, Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "private_tcp", PeerEndpointID: "ep", Target: "5432"}, relay)
	_, _ = conn.Read(make([]byte, 3))
	flows, _, token := pending(t, r)
	if len(flows) != 1 || flows[0].EndedAt != nil {
		t.Fatalf("open flows %+v", flows)
	}
	r.flowsAck(token, nil)
	if !MarkDenied(conn, "not-a-reason") {
		t.Fatal("MarkDenied reported false")
	}
	_ = conn.Close()
	advance(time.Minute)
	flows, _, _ = pending(t, r)
	if len(flows) != 2 {
		t.Fatalf("flows %+v, want the allowed final and one denied", flows)
	}
	var allowed, denied int
	for _, f := range flows {
		switch {
		case f.Outcome == "allowed" && f.EndedAt != nil && f.UploadBytes == 3:
			allowed++
		case f.Outcome == "denied" && f.Reason == "unavailable" && f.Target == "5432" && f.Count == 1:
			denied++
		}
	}
	if allowed != 1 || denied != 1 {
		t.Fatalf("flows %+v", flows)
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
