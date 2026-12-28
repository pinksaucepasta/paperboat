package bandwidth

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"math"
	"net"
	"slices"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// Flow log caps (L11 DESIGN B3): over a cap a flow is not logged and counts into Dropped. Allowed and denied have
// separate caps so a refused peer cannot crowd out the log of admitted streams.
const (
	maxAllowedFlows  = 2048
	maxDeniedBuckets = 512
	// maxDeniedTargets is how many targets one peer's refusals of one kind keep rows of their own; further ones
	// share a row without a target, so a peer varying it cannot fill the table.
	maxDeniedTargets = 16
)

// Identical connections share one row for this long after its first one, with their count, bytes and last time (as
// netbird's flow store aggregates equal flows per window). The server caps and counts a machine's rows per hour, so
// an hour costs a repeating connection one row per counter hour. Refusals get a shorter one: a row reaches the
// audit streams only once it is final, and refusals are what an alert waits for.
const (
	flowSpan   = time.Hour
	deniedSpan = 10 * time.Minute
	// shortFlow is the longest connection that joins another's row; a longer one has a row of its own, and is
	// reported while open only from then on.
	shortFlow = time.Minute
)

// flowEntry is one row of the flow log: a stream of its own, or a bucket of identical ones. An open stream's bytes
// live in up/down (added by meteredConn on every successful I/O, outside the recorder lock) until it ends;
// everything else is guarded by Recorder.mu.
type flowEntry struct {
	flow     nativeflow.Flow
	up, down atomic.Int64
	bucket   flowBucket    // the key this entry accepts merges under; zero when it is not a bucket
	span     time.Duration // how long after its start a bucket accepts them
	sent     *flowVersion  // the growing or open version the server last accepted; nil until then
	offered  bool          // handed out open at least once: the server may hold its row, so it never merges away
	gone     bool          // removed from the table (delivered, rejected, merged or expired)
	quiet    bool          // not in the log until the stream is Used
	// live counts the open streams of an exit node bucket; 0 and unused for every other entry.
	live int
	// held marks a refused row the server already holds as allowed: it keeps its allowed place, not a refusal's.
	held bool
	// account is the peer account the native session proved; the flow names it only once the stream is refused
	// (an allowed online row is attributed by its access session). workspace is the credential's.
	account, workspace string
}

// flowBucket is what makes connections identical: who, from where, in which workspace, to what and with what result.
// accessSessionID is set only when no account is known, and for an exit node, whose sessions have rows of their own.
// The server attributes an allowed row by its first stream's access session.
type flowBucket struct {
	outcome, accessSessionID, workspace, account, endpoint, consumer, target, reason string
}

type flowVersion struct {
	up, down     int64
	count        int
	lastSeen     time.Time
	mode, nodeID string
	growing      bool
}

// flowSent is one flow of the batch flowsPending handed out, as it was then.
type flowSent struct {
	entry *flowEntry
	flow  nativeflow.Flow
}

// flowTable is the recorder's flow log; Recorder.mu guards it.
type flowTable struct {
	entries     map[*flowEntry]struct{}
	buckets     map[flowBucket]*flowEntry
	allowed     int // entries with outcome allowed
	denied      int
	dropped     int64
	token       uint64
	sent        []flowSent
	sentDropped int64
}

// flowState is the flow log as persisted: every flow not yet delivered, and the dropped count.
type flowState struct {
	Flows   []nativeflow.Flow `json:"flows"`
	Dropped int64             `json:"dropped"`
}

// flowClock is the flow log's time: the server's clock, as the usage counters use (tests replace it).
var flowClock = func() time.Time { return serverclock.Now().UTC() }

func newFlowID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(id[:])
}

// flowConsumer is the consumer name a flow row carries; "" means the stream is not logged: a health probe opens
// none, and reading what a terminals list shows is no connection. The server takes only the names of
// flowlog.Consumers.
func flowConsumer(consumer string) string {
	switch {
	case consumer == peerconsumer.HealthProbe, consumer == peerconsumer.TerminalDetails:
		return ""
	case consumer == peerconsumer.Machine:
		return nativeflow.Files
	case consumer == nativeflow.ExitNode:
		return consumer
	case peerconsumer.NetworkCapability(consumer) == "":
		return "unknown"
	}
	return consumer
}

func flowTarget(target string) string {
	if len(target) > nativeflow.MaxTarget {
		return ""
	}
	return target
}

func (t *flowTable) add(e *flowEntry) {
	if t.entries == nil {
		t.entries, t.buckets = map[*flowEntry]struct{}{}, map[flowBucket]*flowEntry{}
	}
	t.entries[e] = struct{}{}
	if e.flow.Outcome == "denied" {
		t.denied++
	} else {
		t.allowed++
	}
}

func (t *flowTable) remove(e *flowEntry) {
	if e.gone {
		return
	}
	e.gone = true
	delete(t.entries, e)
	if t.buckets[e.bucket] == e {
		delete(t.buckets, e.bucket)
	}
	if e.flow.Outcome == "denied" && !e.held {
		t.denied--
	} else {
		t.allowed--
	}
}

// openFlow starts the flow of a stream Wrap metered; nil when the stream is not logged (over the cap, or a consumer
// that is never logged). Called once per stream, never on the I/O path.
func (r *Recorder) openFlow(binding Binding, path Path) *flowEntry {
	consumer, target := flowConsumer(binding.Consumer), flowTarget(binding.Target)
	if binding.Exit {
		consumer, target = nativeflow.ExitNode, ""
	}
	if consumer == "" {
		return nil
	}
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision++
	var key flowBucket
	if binding.Exit {
		// Every connection of one exit node session joins one row per person and device, open ones too.
		key = allowedKey(nativeflow.Flow{AccessSessionID: binding.AccessSessionID, PeerEndpointID: binding.PeerEndpointID, Consumer: consumer}, cmp.Or(binding.PeerAccountID, binding.SessionAccountID), binding.Workspace)
		key.accessSessionID = binding.AccessSessionID
		if b := r.flows.buckets[key]; b != nil && now.Sub(b.flow.StartedAt) < b.span {
			b.live++
			b.flow.Count++
			b.flow.LastSeen, b.flow.Mode, b.flow.NodeID, b.flow.EndedAt, b.flow.CloseReason = now, path.Mode, path.NodeID, nil, ""
			return b
		}
	}
	if r.flows.allowed >= maxAllowedFlows {
		r.flows.dropped++
		return nil
	}
	e := &flowEntry{account: binding.SessionAccountID, workspace: binding.Workspace, quiet: binding.Quiet, flow: nativeflow.Flow{ID: newFlowID(), Outcome: "allowed", Consumer: consumer, Target: target, PeerAccountID: binding.PeerAccountID, PeerEndpointID: binding.PeerEndpointID, Mode: path.Mode, NodeID: path.NodeID, StartedAt: now, LastSeen: now, Count: 1}}
	// A stream the host admitted from its own rules names its peer account and has no access session (usage does the same).
	if binding.PeerAccountID == "" {
		e.flow.AccessSessionID = binding.AccessSessionID
	}
	r.flows.add(e)
	if binding.Exit {
		e.bucket, e.span, e.live = key, flowSpan, 1
		r.flows.buckets[key] = e
	}
	return e
}

func allowedKey(f nativeflow.Flow, account, workspace string) flowBucket {
	key := flowBucket{outcome: "allowed", workspace: workspace, account: account, endpoint: f.PeerEndpointID, consumer: f.Consumer, target: f.Target}
	if account == "" {
		key.accessSessionID = f.AccessSessionID // nobody to compare: only this session's connections are identical
	}
	return key
}

// observeFlowLocked records the last observed path and time of an open flow; hold
// calls it under r.mu.
func observeFlowLocked(e *flowEntry, path Path, now time.Time) {
	if e == nil || e.gone || e.flow.EndedAt != nil {
		return
	}
	e.flow.LastSeen, e.flow.Mode, e.flow.NodeID = now, path.Mode, path.NodeID
}

// showFlow puts a quiet flow into the log.
func (r *Recorder) showFlow(e *flowEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e.quiet {
		e.quiet = false
		r.revision++
	}
}

// endFlow ends one stream of an open flow. A short one that nobody was told about joins the row of the identical
// ones before it, or starts that row.
func (r *Recorder) endFlow(e *flowEntry, reason string) {
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endFlowLocked(e, reason, now)
}

func (r *Recorder) endFlowLocked(e *flowEntry, reason string, now time.Time) {
	if e == nil || e.gone || e.flow.EndedAt != nil {
		return
	}
	r.revision++
	if e.live > 1 {
		e.live--
		e.flow.LastSeen = now
		return
	}
	e.live = 0
	if e.quiet {
		r.flows.remove(e)
		return
	}
	e.settle()
	e.flow.LastSeen, e.flow.EndedAt, e.flow.CloseReason = now, &now, reason
	f := e.flow
	var key flowBucket
	var span time.Duration
	switch {
	case f.Outcome == "denied":
		// Under the caps of a refusal reported as such, however long the stream ran and whatever was handed out.
		key = r.flows.deniedBucket(f.PeerAccountID, f.PeerEndpointID, f.Consumer, f.Target, f.Reason, now)
		e.flow.Target, f.Target = key.target, key.target
		span = now.Sub(f.StartedAt) + deniedSpan
	case e.span != 0 || e.offered || now.Sub(f.StartedAt) >= shortFlow:
		return
	default:
		key, span = allowedKey(f, cmp.Or(f.PeerAccountID, e.account), e.workspace), flowSpan
	}
	b := r.flows.buckets[key]
	if b == nil || now.Sub(b.flow.StartedAt) >= b.span {
		if f.Outcome == "denied" && !e.held && r.flows.denied > maxDeniedBuckets {
			r.flows.dropped += int64(f.Count)
			r.flows.remove(e)
			return
		}
		e.bucket, e.span = key, span
		r.flows.buckets[key] = e
		return
	}
	if e.offered {
		return // the server holds its row: it cannot join another's
	}
	b.flow.Count++
	b.flow.UploadBytes += f.UploadBytes
	b.flow.DownloadBytes += f.DownloadBytes
	b.flow.StartedAt = minTime(b.flow.StartedAt, f.StartedAt)
	b.flow.LastSeen = maxTime(b.flow.LastSeen, now)
	b.flow.Mode, b.flow.NodeID, b.flow.CloseReason = f.Mode, f.NodeID, reason
	end := maxTime(*b.flow.EndedAt, now)
	b.flow.EndedAt = &end
	r.flows.remove(e)
}

// settle moves the live byte counters into the row.
func (e *flowEntry) settle() {
	e.flow.UploadBytes += e.up.Swap(0)
	e.flow.DownloadBytes += e.down.Swap(0)
}

// Denied logs a stream the host refused. Identical refusals share a row. reason is one of nativeflow's denied
// reasons; carriage is what carried the refused request.
func (r *Recorder) Denied(peerAccountID, peerEndpointID, consumer, target, reason string, carriage Carriage) {
	if r == nil {
		return
	}
	path := pathNow(carriage)
	consumer = flowConsumer(consumer)
	if consumer == "" {
		return
	}
	target = flowTarget(target)
	if consumer == nativeflow.ExitNode {
		target = ""
	}
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision++
	reason = deniedReason(reason)
	key := r.flows.deniedBucket(peerAccountID, peerEndpointID, consumer, target, reason, now)
	target = key.target
	if b := r.flows.buckets[key]; b != nil && now.Sub(b.flow.StartedAt) < b.span {
		b.flow.Count++
		b.flow.LastSeen, b.flow.EndedAt = now, &now
		return
	}
	if r.flows.denied >= maxDeniedBuckets {
		r.flows.dropped++
		return
	}
	e := &flowEntry{bucket: key, span: deniedSpan, flow: nativeflow.Flow{ID: newFlowID(), Outcome: "denied", Reason: reason, Consumer: consumer, Target: target, PeerAccountID: peerAccountID, PeerEndpointID: peerEndpointID, Mode: path.Mode, NodeID: path.NodeID, StartedAt: now, LastSeen: now, EndedAt: &now, CloseReason: "closed", Count: 1}}
	r.flows.add(e)
	r.flows.buckets[key] = e
}

// deniedBucket is the bucket of a refusal: one row per peer, consumer, target and reason. Past maxDeniedTargets live
// targets of one peer's refusals of a kind, the rest share a row that claims none. An expired bucket takes no more in,
// so it gives up its target's place.
func (t *flowTable) deniedBucket(account, endpoint, consumer, target, reason string, now time.Time) flowBucket {
	key := flowBucket{outcome: "denied", account: account, endpoint: endpoint, consumer: consumer, target: target, reason: reason}
	if target == "" || t.buckets[key] != nil {
		return key
	}
	kind, n := key, 0
	kind.target = ""
	for other, b := range t.buckets {
		if other.target == "" {
			continue
		}
		if now.Sub(b.flow.StartedAt) >= b.span {
			delete(t.buckets, other)
			continue
		}
		if other.target = ""; other == kind {
			n++
		}
	}
	if n >= maxDeniedTargets {
		return kind
	}
	return key
}

// deniedReason keeps reason inside nativeflow's closed set (the server rejects any other); a caller bug logs the
// refusal as unavailable rather than losing it.
func deniedReason(reason string) string {
	switch reason {
	case "header_invalid", "deadline_passed", "credential", "scope", "unavailable", "login_not_allowed", "revoked":
		return reason
	}
	return "unavailable"
}

// MarkDenied turns the flow of a stream that was wrapped and then refused (a managed-SSH login, a private TCP route
// or binding) into a denied flow with reason, ended: the same row, counted once; bytes after the refusal are not in it.
// It returns false when conn is not metered.
// An open row the server already holds as allowed turns denied there too. A flow that already ended keeps its row, and
// the refusal is logged as its own; so is one stream of an exit node row that holds others.
func MarkDenied(conn net.Conn, reason string) bool {
	c := unwrapMetered(conn)
	if c == nil {
		return false
	}
	if c.flow == nil {
		return true // not logged (over the cap): nothing to change, and the stream is metered
	}
	r, e := c.recorder, c.flow
	reason = deniedReason(reason)
	now := flowClock()
	r.mu.Lock()
	// A refusal names the peer the session proved, online too (the server names it only if the endpoint matches).
	account := cmp.Or(e.flow.PeerAccountID, e.account)
	if e.live > 0 && e.flow.Count > 1 {
		// An exit node row holds other streams: take this one out of it.
		if c.ended.CompareAndSwap(false, true) {
			e.flow.Count--
			r.endFlowLocked(e, "closed", now)
		}
	} else if !e.gone && e.flow.EndedAt == nil && e.flow.Outcome == "allowed" {
		if e.live > 0 {
			// The row of this one stream: it takes no more in.
			c.ended.Store(true)
			e.live, e.span = 0, 0
			delete(r.flows.buckets, e.bucket)
		}
		e.flow.Outcome, e.flow.Reason, e.flow.PeerAccountID, e.quiet = "denied", reason, account, false
		if e.offered {
			e.held = true
		} else {
			r.flows.allowed--
			r.flows.denied++
		}
		r.endFlowLocked(e, "closed", now) // a denied row joins the identical refusals before it
		r.mu.Unlock()
		return true
	}
	already := e.flow.Outcome == "denied"
	f := e.flow
	r.mu.Unlock()
	if !already {
		r.Denied(account, f.PeerEndpointID, f.Consumer, f.Target, reason, c.carriage)
	}
	return true
}

// unwrapMetered finds the meteredConn under conn's wrappers (NetConn, as crypto/tls has, or Unwrap).
func unwrapMetered(conn net.Conn) *meteredConn {
	for range 8 {
		switch c := conn.(type) {
		case *meteredConn:
			return c
		case interface{ NetConn() net.Conn }:
			conn = c.NetConn()
		case interface{ Unwrap() net.Conn }:
			conn = c.Unwrap()
		default:
			return nil
		}
		if conn == nil {
			return nil
		}
	}
	return nil
}

// currentLocked is the flow as it stands, with the live byte counters of an open flow. A bucket is growing while it
// still takes connections in, or has one open.
func (e *flowEntry) currentLocked(now time.Time) nativeflow.Flow {
	f := e.flow
	if f.EndedAt == nil {
		f.UploadBytes += e.up.Load()
		f.DownloadBytes += e.down.Load()
	} else {
		end := *f.EndedAt
		f.EndedAt = &end
	}
	f.Growing = e.span != 0 && (e.live > 0 || now.Sub(f.StartedAt) < e.span)
	return f
}

func versionOf(f nativeflow.Flow) flowVersion {
	return flowVersion{f.UploadBytes, f.DownloadBytes, f.Count, f.LastSeen, f.Mode, f.NodeID, f.Growing}
}

// readyLocked reports whether the entry has something to deliver: a final row, or a growing or long-open one that
// changed since the server last accepted it.
func (e *flowEntry) readyLocked(f nativeflow.Flow, now time.Time) bool {
	switch {
	case e.quiet:
		return false
	case f.EndedAt != nil && !f.Growing:
		return true
	case f.EndedAt == nil && e.span == 0 && now.Sub(f.StartedAt) < shortFlow:
		return false // it may still be one of many identical short ones
	}
	return e.sent == nil || *e.sent != versionOf(f)
}

// flowsPending returns up to limit flows to deliver (oldest first) and the dropped count, and remembers them under
// token for flowsAck. Ended flows older than the delivery window (by last_seen) that never got through are dropped.
func (r *Recorder) flowsPending(limit int) (flows []nativeflow.Flow, dropped int64, token uint64) {
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	var ready []flowSent
	for e := range r.flows.entries {
		f := e.currentLocked(now)
		if f.EndedAt != nil && now.Sub(f.LastSeen) > retention {
			r.flows.dropped += int64(f.Count)
			r.flows.remove(e)
			continue
		}
		if e.readyLocked(f, now) {
			ready = append(ready, flowSent{e, f})
		}
	}
	slices.SortFunc(ready, func(a, b flowSent) int {
		return cmp.Or(a.flow.StartedAt.Compare(b.flow.StartedAt), cmp.Compare(a.flow.ID, b.flow.ID))
	})
	ready = ready[:min(len(ready), max(limit, 0))]
	// The server refuses a batch with more than MaxDropped: send that much, the rest goes with a later batch.
	dropped = min(r.flows.dropped, nativeflow.MaxDropped)
	flows = make([]nativeflow.Flow, len(ready))
	for i, s := range ready {
		flows[i] = s.flow
		s.entry.offered = true
		// Handed out as final: it takes nothing more in, even if the clock steps back before the receipt.
		if s.flow.EndedAt != nil && !s.flow.Growing && r.flows.buckets[s.entry.bucket] == s.entry {
			delete(r.flows.buckets, s.entry.bucket)
		}
	}
	r.flows.token++
	r.flows.sent, r.flows.sentDropped = ready, dropped
	return flows, dropped, r.flows.token
}

// flowsAck records the server's receipt for the batch flowsPending handed out under token: delivered final flows
// and every rejected index leave the table; a delivered open or growing flow is not sent again until it changes.
func (r *Recorder) flowsAck(token uint64, rejected []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if token != r.flows.token { // a batch of only the dropped count is acknowledged too; a repeat ack subtracts 0
		return
	}
	for i, s := range r.flows.sent {
		if s.entry.gone {
			continue
		}
		if s.flow.EndedAt != nil && !s.flow.Growing || slices.Contains(rejected, i) {
			r.flows.remove(s.entry)
			continue
		}
		v := versionOf(s.flow)
		s.entry.sent = &v
	}
	r.flows.dropped = max(r.flows.dropped-r.flows.sentDropped, 0)
	r.flows.sent, r.flows.sentDropped = nil, 0
}

// flowsDirty reports whether the flow log has anything to deliver.
func (r *Recorder) flowsDirty() bool {
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.flows.dropped > 0 {
		return true
	}
	for e := range r.flows.entries {
		if e.readyLocked(e.currentLocked(now), now) {
			return true
		}
	}
	return false
}

// flowsExport is the flow log to persist: every flow not yet delivered, open ones with their bytes so far.
func (r *Recorder) flowsExport() flowState {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := flowState{Flows: make([]nativeflow.Flow, 0, len(r.flows.entries)), Dropped: r.flows.dropped}
	now := flowClock()
	for e := range r.flows.entries {
		if !e.quiet {
			state.Flows = append(state.Flows, e.currentLocked(now))
		}
	}
	slices.SortFunc(state.Flows, func(a, b nativeflow.Flow) int { return cmp.Compare(a.ID, b.ID) })
	return state
}

// flowsImport restores a persisted flow log when the recorder opens. The streams of every flow still open died with
// the previous process: each ends at its last_seen as host_restarted. Imported flows are final (never merged again).
func (r *Recorder) flowsImport(s flowState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision++
	r.addDroppedLocked(min(max(s.Dropped, 0), nativeflow.MaxDropped)) // a file's count is bounded like a batch's
	for _, f := range s.Flows {
		// A row's count is bounded like the file's, so the sum can never wrap negative: the server refuses a batch
		// with a negative or oversized dropped count and the upload would retry it forever.
		f.Count = int(min(max(int64(f.Count), 1), nativeflow.MaxDropped))
		if f.Outcome != "allowed" && f.Outcome != "denied" || f.ID == "" || f.UploadBytes < 0 || f.DownloadBytes < 0 || !validFlowTarget(f.Target) {
			r.addDroppedLocked(int64(f.Count)) // not a row this log wrote: the server would refuse it
			continue
		}
		f.Growing = false // nothing joins a row of the previous process
		if f.EndedAt == nil {
			end := f.LastSeen
			f.EndedAt, f.CloseReason = &end, "host_restarted"
		}
		e := &flowEntry{flow: f}
		if f.Outcome == "denied" && r.flows.denied >= maxDeniedBuckets || f.Outcome != "denied" && r.flows.allowed >= maxAllowedFlows {
			r.addDroppedLocked(int64(f.Count))
			continue
		}
		r.flows.add(e)
	}
}

// addDroppedLocked adds to the dropped count and saturates at the largest int64 instead of wrapping.
func (r *Recorder) addDroppedLocked(n int64) {
	if r.flows.dropped > math.MaxInt64-n {
		r.flows.dropped = math.MaxInt64
		return
	}
	r.flows.dropped += n
}

// validFlowTarget is the server's Target rule (flowlog validFlow): at most MaxTarget bytes, printable.
func validFlowTarget(target string) bool {
	if len(target) > nativeflow.MaxTarget {
		return false
	}
	for _, r := range target {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
