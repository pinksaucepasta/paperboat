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
)

// flowEntry is one row of the flow log: an open or ended stream, or a coalesced bucket. The stream's bytes live in
// up/down (added by meteredConn on every successful I/O, outside the recorder lock) until the flow ends; everything
// else is guarded by Recorder.mu.
type flowEntry struct {
	flow     nativeflow.Flow
	up, down atomic.Int64
	bucket   flowBucket   // the key this ended entry accepts merges under; zero when it is not a bucket
	sent     *flowVersion // the open version the server last accepted; nil until then
	offered  bool         // handed out open at least once: the server may hold its row, so it never merges
	gone     bool         // removed from the table (delivered, rejected, merged or expired)
	// account is the peer account the native session proved; the flow names it only once the stream is refused
	// (an allowed online row is attributed by its access session).
	account string
}

// flowBucket coalesces short flows of one UTC minute. Denied buckets leave the target out of the key, so a refused
// peer varying it cannot fill the table. Allowed buckets also key on the access session: the server attributes an
// allowed row by it, so two sessions never share a row.
type flowBucket struct {
	outcome, accessSessionID, account, endpoint, consumer, target, reasonOrMode string
	minute                                                                      int64
}

type flowVersion struct {
	up, down     int64
	lastSeen     time.Time
	mode, nodeID string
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

// flowConsumer is the consumer name a flow row carries; "" means the stream is not logged. The server
// takes only the names of flowlog.Consumers.
func flowConsumer(consumer string) string {
	switch {
	case consumer == peerconsumer.HealthProbe:
		return ""
	case consumer == peerconsumer.TerminalDetails:
		return peerconsumer.Terminal
	case consumer == peerconsumer.Machine, peerconsumer.NetworkCapability(consumer) == "":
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

func minuteOf(t time.Time) int64 { return t.Unix() / 60 }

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
	if e.flow.Outcome == "denied" {
		t.denied--
	} else {
		t.allowed--
	}
}

// openFlow starts the flow of a stream Wrap metered; nil when the stream is not logged (over the cap, or a consumer
// that is never logged). Called once per stream, never on the I/O path.
func (r *Recorder) openFlow(binding Binding, path Path) *flowEntry {
	consumer := flowConsumer(binding.Consumer)
	if consumer == "" {
		return nil
	}
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision++
	if r.flows.allowed >= maxAllowedFlows {
		r.flows.dropped++
		return nil
	}
	e := &flowEntry{account: binding.SessionAccountID, flow: nativeflow.Flow{ID: newFlowID(), Outcome: "allowed", Consumer: consumer, Target: flowTarget(binding.Target), PeerAccountID: binding.PeerAccountID, PeerEndpointID: binding.PeerEndpointID, Mode: path.Mode, NodeID: path.NodeID, StartedAt: now, LastSeen: now, Count: 1}}
	// A stream the host admitted from its own rules names its peer account and has no access session (usage does the same).
	if binding.PeerAccountID == "" {
		e.flow.AccessSessionID = binding.AccessSessionID
	}
	r.flows.add(e)
	return e
}

// observeFlowLocked records the last observed path and time of an open flow; hold
// calls it under r.mu.
func observeFlowLocked(e *flowEntry, path Path, now time.Time) {
	if e == nil || e.gone || e.flow.EndedAt != nil {
		return
	}
	e.flow.LastSeen, e.flow.Mode, e.flow.NodeID = now, path.Mode, path.NodeID
}

// endFlow ends an open flow once. A short flow (opened and ended in one UTC minute, never sent open) joins its
// minute's bucket, which is delivered after the minute has passed.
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
	e.flow.UploadBytes, e.flow.DownloadBytes = e.up.Load(), e.down.Load()
	e.flow.EndedAt, e.flow.CloseReason = &now, reason
	if e.offered || minuteOf(e.flow.StartedAt) != minuteOf(now) {
		return
	}
	f := e.flow
	key := flowBucket{outcome: "allowed", accessSessionID: f.AccessSessionID, account: f.PeerAccountID, endpoint: f.PeerEndpointID, consumer: f.Consumer, target: f.Target, reasonOrMode: f.Mode, minute: minuteOf(now)}
	if f.Outcome == "denied" {
		key = deniedKey(f.PeerAccountID, f.PeerEndpointID, f.Consumer, f.Reason, now)
	}
	b := r.flows.buckets[key]
	if b == nil {
		e.bucket = key
		r.flows.buckets[key] = e
		return
	}
	if b.flow.Target != f.Target {
		b.flow.Target = "" // only reachable for denied keys, which leave the target out: the row claims none
	}
	b.flow.Count++
	b.flow.UploadBytes += f.UploadBytes
	b.flow.DownloadBytes += f.DownloadBytes
	b.flow.StartedAt = minTime(b.flow.StartedAt, f.StartedAt)
	b.flow.LastSeen = maxTime(b.flow.LastSeen, f.LastSeen)
	end := maxTime(*b.flow.EndedAt, now)
	b.flow.EndedAt = &end
	r.flows.remove(e)
}

// Denied logs a stream the host refused. Refusals of one peer, consumer and reason in one UTC minute share a row.
// reason is one of nativeflow's denied reasons.
// carriage is what carried the refused request.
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
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision++
	reason = deniedReason(reason)
	key := deniedKey(peerAccountID, peerEndpointID, consumer, reason, now)
	if b := r.flows.buckets[key]; b != nil {
		b.flow.Count++
		b.flow.LastSeen, b.flow.EndedAt = now, &now
		if b.flow.Target != target {
			b.flow.Target = "" // the refusals named different targets: the row claims none
		}
		return
	}
	if r.flows.denied >= maxDeniedBuckets {
		r.flows.dropped++
		return
	}
	e := &flowEntry{bucket: key, flow: nativeflow.Flow{ID: newFlowID(), Outcome: "denied", Reason: reason, Consumer: consumer, Target: target, PeerAccountID: peerAccountID, PeerEndpointID: peerEndpointID, Mode: path.Mode, NodeID: path.NodeID, StartedAt: now, LastSeen: now, EndedAt: &now, CloseReason: "closed", Count: 1}}
	r.flows.add(e)
	r.flows.buckets[key] = e
}

// deniedKey is the bucket of a refusal: one row per peer, consumer and reason in one UTC minute, target left out.
func deniedKey(account, endpoint, consumer, reason string, now time.Time) flowBucket {
	return flowBucket{outcome: "denied", account: account, endpoint: endpoint, consumer: consumer, reasonOrMode: reason, minute: minuteOf(now)}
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
// A flow already handed to the server as allowed keeps that outcome (its row is not changed by later uploads), so the
// refusal is logged as its own denied row instead; likewise when the flow already ended.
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
	if !e.gone && e.flow.EndedAt == nil && !e.offered && e.flow.Outcome == "allowed" {
		e.flow.Outcome, e.flow.Reason, e.flow.PeerAccountID = "denied", reason, account
		r.flows.allowed--
		r.flows.denied++
		r.endFlowLocked(e, "closed", now) // a denied row arrives final; it joins the minute's refusals of this peer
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

// currentLocked is the flow as it stands, with the live byte counters of an open flow.
func (e *flowEntry) currentLocked() nativeflow.Flow {
	f := e.flow
	if f.EndedAt == nil {
		f.UploadBytes, f.DownloadBytes = e.up.Load(), e.down.Load()
	} else {
		end := *f.EndedAt
		f.EndedAt = &end
	}
	return f
}

func versionOf(f nativeflow.Flow) flowVersion {
	return flowVersion{f.UploadBytes, f.DownloadBytes, f.LastSeen, f.Mode, f.NodeID}
}

// readyLocked reports whether the entry has something to deliver: an ended flow (a bucket only once its minute has
// passed), or an open flow that changed since the server last accepted it.
func (e *flowEntry) readyLocked(f nativeflow.Flow, now time.Time) bool {
	if f.EndedAt == nil {
		return e.sent == nil || *e.sent != versionOf(f)
	}
	return e.bucket == (flowBucket{}) || minuteOf(now) > e.bucket.minute
}

// flowsPending returns up to limit flows to deliver (oldest first) and the dropped count, and remembers them under
// token for flowsAck. Ended flows older than the delivery window (by last_seen) that never got through are dropped.
func (r *Recorder) flowsPending(limit int) (flows []nativeflow.Flow, dropped int64, token uint64) {
	now := flowClock()
	r.mu.Lock()
	defer r.mu.Unlock()
	var ready []flowSent
	for e := range r.flows.entries {
		f := e.currentLocked()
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
		if s.flow.EndedAt != nil && r.flows.buckets[s.entry.bucket] == s.entry {
			delete(r.flows.buckets, s.entry.bucket) // final now: no more merges
		}
	}
	r.flows.token++
	r.flows.sent, r.flows.sentDropped = ready, dropped
	return flows, dropped, r.flows.token
}

// flowsAck records the server's receipt for the batch flowsPending handed out under token: delivered ended flows
// and every rejected index leave the table; a delivered open flow is not sent again until it changes.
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
		if s.flow.EndedAt != nil || slices.Contains(rejected, i) {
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
		if e.readyLocked(e.currentLocked(), now) {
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
	for e := range r.flows.entries {
		state.Flows = append(state.Flows, e.currentLocked())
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
