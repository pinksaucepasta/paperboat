package bandwidth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const maxCounters = 8192
const maxStateBytes = 8 << 20
const retention = 7 * 24 * time.Hour

// The recorder reports once when it starts, so the server knows this installation reports usage, and
// then only when something changed, batched to at most one report per batchInterval. An idle machine
// sends nothing (PR-03; prior art: an idle Tailscale node makes almost no control requests).
const flushInterval = 10 * time.Second
const batchInterval = 5 * time.Minute

type Sink interface {
	ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error
	ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error)
}
type counter struct {
	Report api.NativeUsageReport `json:"report"`
	Dirty  bool                  `json:"dirty"`
}
type State struct {
	Counters        map[string]counter `json:"counters"`
	UnrecordedBytes int64              `json:"unrecorded_bytes"`
	ExpiredBytes    int64              `json:"expired_bytes"`
	LastDelivered   time.Time          `json:"last_delivered"`
	Incomplete      bool               `json:"incomplete"`
	CleanShutdown   bool               `json:"clean_shutdown"`
}
type Recorder struct {
	mu           sync.Mutex
	flushPermit  chan struct{}
	state        State
	path         string
	sink         Sink
	observeError func(error)
	cancel       context.CancelFunc
	done         chan struct{}
	// revision counts recorded additions; delivered is the revision of the last
	// successful report, sent at reported.
	revision, delivered uint64
	reported            time.Time
	// usageRetryAt is when the periodic flush may try again after usageFailures failed reports in a row.
	usageRetryAt  time.Time
	usageFailures int
	// ids memoizes key for the current minute: add runs on every metered read and write, and key
	// encodes and hashes the counter's identity. Cleared when the minute changes, so it stays small.
	ids       map[counterIdentity]string
	idsMinute time.Time
	// held are the bytes of the current flushInterval, due those of the one before: a byte is attributed to what carried
	// it only after it had time to leave (settle).
	held, due map[heldKey]heldBytes
	flows     flowTable
	// The flow log's own state file; flowsSent is when an upload last got through, flowsSaved the bytes last
	// written, flowsRefused whether the server refused flows in this upload. Only the flush loop (then Close) uses them.
	// flowsReport reports flow evidence lost or not delivered, once per failure streak.
	flowsPath     string
	flowsSent     time.Time
	flowsRetryAt  time.Time
	flowsFailures int
	flowsRefused  bool
	flowsSaved    []byte
	flowsReport   errorreport.Streak
}

// heldKey is one stream, direction and usage minute.
type heldKey struct {
	conn   *meteredConn
	upload bool
	minute time.Time
}
type heldBytes struct {
	n    int64
	at   time.Time // the last of them
	path Path      // where the peer's data went then
}

// relayedSlack is how many bytes of a stream the relays did not count still are the relay's while the peer is on one: a host
// meters private HTTP as the origin's HTTP/1, whose headers are larger than the HTTP/3 the relay carries.
const relayedSlack = 64 << 10

type counterIdentity struct {
	accessSessionID, streamID, consumer, mode, nodeID, peerAccountID string
}

// Open recovers pending absolute counters. Only one recorder owns a host's
// state file; listeners finish before their owning host drains this recorder.
func Open(path string, sink Sink, observeError func(error)) (*Recorder, error) {
	if sink == nil || path == "" {
		return nil, errors.New("invalid bandwidth recorder")
	}
	r := &Recorder{path: path, flowsPath: flowStatePath(path), sink: sink, observeError: observeError, state: State{Counters: map[string]counter{}}, done: make(chan struct{}), flushPermit: make(chan struct{}, 1),
		flowsReport: errorreport.Streak{Component: "paperboat-daemon", Operation: "bandwidth", Code: "control_request_failed"}}
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() > maxStateBytes {
			return nil, errors.New("invalid bandwidth state file")
		}
		f, openErr := os.Open(path)
		if openErr != nil {
			return nil, recorderFailure{"diagnostic_storage", openErr}
		}
		body, readErr := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
		decodeErr := json.Unmarshal(body, &r.state)
		closeErr := f.Close()
		if readErr != nil || closeErr != nil {
			return nil, recorderFailure{"diagnostic_storage", errors.Join(readErr, closeErr)}
		}
		if len(body) > maxStateBytes {
			return nil, recorderFailure{"diagnostic_storage", errors.New("bandwidth state exceeds storage limit")}
		}
		if decodeErr != nil {
			if err := atomicfile.Write(path+".corrupt", body, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
				return nil, recorderFailure{"diagnostic_storage", err}
			}
			r.state = State{Counters: map[string]counter{}, Incomplete: true}
		}
		if !r.state.CleanShutdown {
			r.state.Incomplete = true
		}
		if len(r.state.Counters) > maxCounters {
			return nil, errors.New("bandwidth state exceeds counter limit")
		}
		if r.state.Counters == nil {
			r.state.Counters = map[string]counter{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, recorderFailure{"diagnostic_storage", err}
	}
	r.state.CleanShutdown = false
	r.loadFlows()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		defer safego.Report()
		defer close(r.done)
		ticker := time.NewTicker(flushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				r.settle(false)
				if !r.idle(now) {
					request, stop := context.WithTimeout(ctx, 5*time.Second)
					err := r.Flush(request)
					stop()
					if ctx.Err() == nil && r.observeError != nil {
						r.observeError(err)
					}
				}
				// After the usage report, on its own request: the flow log never delays billing.
				if r.flowsDue(now) {
					r.uploadFlows(ctx, now)
				}
			}
		}
	}()
	return r, nil
}

// idle reports whether a periodic flush has nothing to deliver yet: nothing changed since the last
// report, or the last report was less than batchInterval ago.
func (r *Recorder) idle(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.usageRetryAt) {
		return true
	}
	if r.reported.IsZero() {
		return false
	}
	return r.revision == r.delivered || now.Sub(r.reported) < batchInterval
}

func key(report api.NativeUsageReport) string {
	value, _ := json.Marshal([]string{report.AccessSessionID, report.StreamID, report.Consumer, report.Mode, report.NodeID, report.IntervalStart.Format(time.RFC3339), report.PeerAccountID})
	return fmt.Sprintf("%x", sha256.Sum256(value))
}

// hold keeps n bytes a stream moved until settle attributes them; path is where the peer's data goes now (the flow log).
func (r *Recorder) hold(c *meteredConn, n int64, upload bool, path Path, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	observeFlowLocked(c.flow, path, now)
	id := heldKey{c, upload, now.Truncate(time.Minute)}
	if r.held == nil {
		r.held = make(map[heldKey]heldBytes)
	}
	r.held[id] = heldBytes{r.held[id].n + n, now, path}
}

// settle attributes the bytes held since before the last call to what carried them; all settles every held byte, when
// the recorder ends.
func (r *Recorder) settle(all bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	due := []map[heldKey]heldBytes{r.due}
	r.due, r.held = r.held, nil
	if all {
		due, r.due = append(due, r.due), nil
	}
	for _, batch := range due {
		for id, bytes := range batch {
			path, direct := Path{Mode: "direct"}, bytes.n
			if id.conn.carriage == (Edge{}) {
				path.Mode = "edge"
			}
			for node, n := range id.conn.carriage.Relayed(id.upload, bytes.n) {
				r.addLocked(id.conn.binding, Path{Mode: "relay", NodeID: node}, n, id.upload, bytes.at)
				direct -= n
			}
			if bytes.path.Mode == "relay" && direct <= relayedSlack {
				path = bytes.path
			}
			if direct > 0 {
				r.addLocked(id.conn.binding, path, direct, id.upload, bytes.at)
			}
		}
	}
}

func (r *Recorder) addLocked(binding Binding, path Path, n int64, upload bool, now time.Time) {
	r.revision++
	start := now.Truncate(time.Minute)
	report := api.NativeUsageReport{AccessSessionID: binding.AccessSessionID, StreamID: binding.StreamID, Consumer: binding.Consumer, Mode: path.Mode, NodeID: path.NodeID, IntervalStart: start, IntervalEnd: now, PeerAccountID: binding.PeerAccountID}
	if !r.idsMinute.Equal(start) {
		r.ids, r.idsMinute = make(map[counterIdentity]string), start
	}
	identity := counterIdentity{binding.AccessSessionID, binding.StreamID, binding.Consumer, path.Mode, path.NodeID, binding.PeerAccountID}
	id, known := r.ids[identity]
	if !known {
		id = key(report)
		r.ids[identity] = id
	}
	value, exists := r.state.Counters[id]
	if !exists && len(r.state.Counters) >= maxCounters {
		// Evict only acknowledged, completed buckets. Pending bytes must not be
		// silently replaced when the control plane is unavailable.
		for k, c := range r.state.Counters {
			if !c.Dirty && c.Report.IntervalStart.Before(start) {
				delete(r.state.Counters, k)
			}
		}
		if len(r.state.Counters) >= maxCounters {
			r.state.UnrecordedBytes += n
			return
		}
	}
	if !exists {
		value.Report = report
	}
	if now.After(value.Report.IntervalEnd) {
		value.Report.IntervalEnd = now
	}
	if upload {
		value.Report.UploadBytes += n
	} else {
		value.Report.DownloadBytes += n
	}
	value.Dirty = true
	r.state.Counters[id] = value
}

// Copy counters under the packet-path lock, then marshal and fsync outside it.
// flushPermit serializes durable snapshots. Like Tailscale clientmetric.Metric.Add
// (~/ref/tailscale/util/clientmetric/clientmetric.go), accounting never waits on
// storage or control-plane delivery while holding the in-memory counter lock.
func (r *Recorder) persistenceSnapshotLocked() State {
	state := r.state
	state.Counters = make(map[string]counter, len(r.state.Counters))
	for id, value := range r.state.Counters {
		state.Counters[id] = value
	}
	return state
}

func (r *Recorder) persist(state State) error {
	value, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(value) > maxStateBytes {
		return errors.New("bandwidth state exceeds storage limit")
	}
	return atomicfile.Write(r.path, value, atomicfile.CurrentOwnerOptions(0o600))
}

func (r *Recorder) Flush(ctx context.Context) error {
	return r.flush(ctx, false)
}

func (r *Recorder) flush(ctx context.Context, cleanShutdown bool) error {
	select {
	case r.flushPermit <- struct{}{}:
		defer func() { <-r.flushPermit }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	if cleanShutdown {
		r.state.CleanShutdown = true
	}
	now := serverclock.Now().UTC()
	revision := r.revision
	for id, c := range r.state.Counters {
		if now.Sub(c.Report.IntervalStart) > retention {
			if c.Dirty {
				r.state.ExpiredBytes += c.Report.UploadBytes + c.Report.DownloadBytes
			}
			delete(r.state.Counters, id)
		}
	}
	snapshot := r.persistenceSnapshotLocked()
	r.mu.Unlock()
	if err := r.persist(snapshot); err != nil {
		return recorderFailure{"diagnostic_storage", err}
	}
	keys := make([]string, 0, len(snapshot.Counters))
	for id, c := range snapshot.Counters {
		if c.Dirty {
			keys = append(keys, id)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		if err := r.sink.ReportNativeUsage(ctx, []api.NativeUsageReport{}, snapshot.UnrecordedBytes, snapshot.ExpiredBytes, snapshot.Incomplete); err != nil {
			return r.usageRefused(err)
		}
		r.markReported(revision)
		return nil
	}
	for len(keys) > 0 {
		count := min(len(keys), 64)
		batch := make([]api.NativeUsageReport, 0, count)
		for _, id := range keys[:count] {
			batch = append(batch, snapshot.Counters[id].Report)
		}
		if err := r.sink.ReportNativeUsage(ctx, batch, snapshot.UnrecordedBytes, snapshot.ExpiredBytes, snapshot.Incomplete); err != nil {
			return r.usageRefused(err)
		}
		r.mu.Lock()
		for i, id := range keys[:count] {
			value := r.state.Counters[id]
			if value.Report == batch[i] {
				value.Dirty = false
				r.state.Counters[id] = value
			}
		}
		r.state.LastDelivered = time.Now().UTC()
		acknowledged := r.persistenceSnapshotLocked()
		r.mu.Unlock()
		if err := r.persist(acknowledged); err != nil {
			return recorderFailure{"diagnostic_storage", err}
		}
		keys = keys[count:]
	}
	r.markReported(revision)
	return nil
}

// usageRefused sets when the periodic flush may try again (see retryWait) and returns the delivery failure.
func (r *Recorder) usageRefused(err error) error {
	r.mu.Lock()
	r.usageFailures++
	r.usageRetryAt = time.Now().Add(retryWait(err, r.usageFailures))
	r.mu.Unlock()
	return recorderFailure{"control_request", err}
}

// failureWait is the wait after the n-th failed upload in a row: flushInterval doubling to batchInterval, jittered
// so machines that failed together do not retry together (shared/backoff; tests replace it to drop the jitter).
var failureWait = func(n int) time.Duration { return backoff.Retry(n, flushInterval, batchInterval) }

// retryWait is how long the usage report or the flow upload stays quiet after its failures-th failure in a row,
// whatever the failure (a 404 from a server without the route, a 500, a network error): the longer of the server's
// Retry-After and the back-off, never above batchInterval. The data stays queued; only the retry rate changes.
func retryWait(err error, failures int) time.Duration {
	return min(max(retryDelay(err), failureWait(failures)), batchInterval)
}

// retryDelay is the Retry-After of a 429 or 503 answer, capped at batchInterval so a wrong header never holds a
// report back longer than normal batching; 0 for any other failure.
func retryDelay(err error) time.Duration {
	var refused *api.APIError
	if !errors.As(err, &refused) || refused.Status != http.StatusTooManyRequests && refused.Status != http.StatusServiceUnavailable {
		return 0
	}
	return min(refused.RetryAfter, batchInterval)
}

// markReported records a successful report covering additions up to revision.
func (r *Recorder) markReported(revision uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = max(r.delivered, revision)
	r.reported = time.Now()
	r.usageFailures, r.usageRetryAt = 0, time.Time{}
}

// CheckpointAndClose stops uploads and durably retains final absolute counters.
// Native service replacement must not wait for the control plane: the next
// process resumes delivery from this file without losing billing evidence.
func (r *Recorder) CheckpointAndClose(ctx context.Context) error {
	r.cancel()
	select {
	case <-r.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case r.flushPermit <- struct{}{}:
		defer func() { <-r.flushPermit }()
	case <-ctx.Done():
		return ctx.Err()
	}
	r.settle(true)
	r.mu.Lock()
	r.state.CleanShutdown = true
	snapshot := r.persistenceSnapshotLocked()
	r.mu.Unlock()
	r.closeFlows()
	if err := r.persist(snapshot); err != nil {
		return recorderFailure{"diagnostic_storage", err}
	}
	return nil
}

func (r *Recorder) Close(ctx context.Context) error {
	r.cancel()
	select {
	case <-r.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	r.settle(true)
	r.closeFlows()
	return r.flush(ctx, true)
}

func (r *Recorder) Snapshot() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return State{UnrecordedBytes: r.state.UnrecordedBytes, ExpiredBytes: r.state.ExpiredBytes, LastDelivered: r.state.LastDelivered, Incomplete: r.state.Incomplete}
}

// recorderFailure retains a retry's original cause without exposing state paths
// or server response contents to callers or diagnostic presentation.
type recorderFailure struct {
	stage string
	cause error
}

func (recorderFailure) Error() string             { return "bandwidth reporting failed" }
func (f recorderFailure) Unwrap() error           { return f.cause }
func (f recorderFailure) DiagnosticStage() string { return f.stage }
func (f recorderFailure) DiagnosticCode() string {
	if f.stage == "diagnostic_storage" {
		return "diagnostic_storage_unavailable"
	}
	return "control_request_failed"
}
