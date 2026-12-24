package runtime

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

var ErrWorkerInvalid = errors.New("runtime worker configuration is invalid")

type UsageWorker struct {
	Reporter *reporting.Reporter
	Queue    *usage.Queue
	Sink     control.UsageSink
	Prepare  interface {
		Flush() error
		FlushDue() error
	}
	Persist  func() error
	Interval time.Duration
	Pulse    <-chan time.Time

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr error
	saved   *usage.QueueMark // the queue as it is on disk
}

func (w *UsageWorker) Start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Queue == nil || w.Sink == nil || (w.Pulse == nil && w.Interval <= 0) || w.done != nil {
		return ErrWorkerInvalid
	}
	workerCtx, cancel := context.WithCancel(ctx)
	w.cancel, w.done = cancel, make(chan struct{})
	w.markSaved()
	go w.run(workerCtx)
	return nil
}

func (w *UsageWorker) run(ctx context.Context) {
	defer safego.Report()
	defer close(w.done)
	if w.Pulse != nil {
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-w.Pulse:
				if !ok {
					return
				}
				_, _, err := w.deliver(ctx)
				w.recordError(ctx, err)
			}
		}
	}
	ticker := time.NewTicker(w.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			var err error
			if w.Prepare != nil {
				err = w.Prepare.FlushDue()
			}
			_, _, err = w.send(ctx, err)
			w.recordError(ctx, err)
		}
	}
}

// usageBatchLimit bounds one drain so a tick cannot starve shutdown or hold the loop forever.
const usageBatchLimit = 2048

// usagePersistEvery bounds how many acknowledged reports a crash can resend (the server
// de-duplicates by operation id, so a resend is safe, only wasteful).
const usagePersistEvery = 256

// deliver reports everything counted so far.
func (w *UsageWorker) deliver(ctx context.Context) (control.UsageResult, bool, error) {
	w.markSaved()
	var flushErr error
	if w.Prepare != nil {
		flushErr = w.Prepare.Flush()
	}
	return w.send(ctx, flushErr)
}

// markSaved: the queue the worker starts with came from disk.
func (w *UsageWorker) markSaved() {
	if w.saved == nil {
		mark := w.Queue.Mark()
		w.saved = &mark
	}
}

// persist writes the queue if a restart would miss something: a report still to deliver, a new refusal, or a delivered
// report the disk still holds. A queue filled and emptied since the last write needs none, so an edge whose reports
// arrive writes nothing.
func (w *UsageWorker) persist() error {
	mark := w.Queue.Mark()
	if w.Persist == nil || mark == *w.saved || mark.Reports == 0 && w.saved.Reports == 0 && mark.Refused == w.saved.Refused {
		return nil
	}
	if err := w.Persist(); err != nil {
		return err
	}
	w.saved = &mark
	return nil
}

// send sends queued reports until the queue is empty, a send fails or the batch limit is
// reached, and persists every usagePersistEvery reports and at the end. One report per tick capped delivery at 1/Interval and let the
// queue fill, after which the meter refuses new streams. A failed flush (queue full for a new key) must not stop
// draining: delivering is what makes room again.
func (w *UsageWorker) send(ctx context.Context, flushErr error) (control.UsageResult, bool, error) {
	var last control.UsageResult
	var sent bool
	sendErr := flushErr
	unsaved := 0
	for i := 0; i < usageBatchLimit && ctx.Err() == nil; i++ {
		result, delivered, err := control.DeliverNext(ctx, w.Queue, w.Sink)
		if errors.Is(err, control.ErrUsageRefused) {
			// The refused report is a dead letter now: say so once and go on with the next one.
			sendErr = errors.Join(sendErr, err)
			continue
		}
		if err != nil {
			sendErr = errors.Join(sendErr, err)
			break
		}
		if !delivered {
			break
		}
		last, sent = result, true
		if unsaved++; unsaved >= usagePersistEvery {
			if err := w.persist(); err != nil {
				return control.UsageResult{}, true, errors.Join(sendErr, err)
			}
			unsaved = 0
		}
	}
	if err := w.persist(); err != nil {
		return control.UsageResult{}, sent, errors.Join(sendErr, err)
	}
	return last, sent, sendErr
}

func (w *UsageWorker) recordError(ctx context.Context, err error) {
	w.mu.Lock()
	w.lastErr = err
	w.mu.Unlock()
	observeWorkerFailure(ctx, w.Reporter, "usage_delivery", err)
}

func (w *UsageWorker) LastError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

func (w *UsageWorker) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		_, delivered, err := w.deliver(ctx)
		if err != nil {
			return err
		}
		if !delivered {
			return nil
		}
	}
}

type NodeWorker struct {
	Reporter     *reporting.Reporter
	Manager      *node.Manager
	Sink         control.NodeSink
	Registration control.NodeRegistration
	Interval     time.Duration
	Pulse        <-chan time.Time
	Now          func() time.Time
	// Metrics, when set, supplies the report sent with each heartbeat.
	Metrics func(time.Time) *nodemetrics.Report
	// OnAnswer, when set, applies each heartbeat answer (the server's ingress limits).
	OnAnswer func(control.NodeAnswer) error
	// Drain, when set, runs once per drain order (an answer carrying drain_deadline) in its own goroutine: it tells
	// every carrier the edge is going away and returns when they are idle or at the deadline. The node keeps
	// heartbeating ready and keeps accepting: an operator Drain is not this process stopping, and a Resume (an answer
	// without a deadline) ends the order, so a later drain sends again.
	Drain func(ctx context.Context, deadline time.Time)
	// Ready, when set, is closed once the server has recorded this process as ready (a
	// heartbeat reporting ready succeeded). The server refuses runtime, private access and
	// browser access requests from an unready node, so their callers wait on it.
	Ready chan struct{}

	readyOnce sync.Once
	drains    sync.WaitGroup
	drained   int64 // the deadline already sent; 0 when no drain order stands (run's goroutine only)
	// refusedWait and refusedUntil back off registration while the server refuses this node (Start, then run's goroutine).
	refusedWait  time.Duration
	refusedUntil time.Time
	mu           sync.Mutex
	cancel       context.CancelFunc
	done         chan struct{}
	lastErr      error
}

func (w *NodeWorker) Start(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Manager == nil || w.Sink == nil || (w.Pulse == nil && w.Interval <= 0) || w.done != nil {
		return ErrWorkerInvalid
	}
	answer, err := w.Manager.RegisterAndHeartbeat(ctx, w.Sink, w.Registration, w.now())
	if errors.Is(err, control.ErrNodeRefused) {
		// Exiting would only restart into the same refusal every few seconds: stay up, unready, and ask again on backoff.
		w.refused(ctx, err, w.now())
		w.lastErr = err // w.mu is held: recordError would deadlock
		observeWorkerFailure(ctx, w.Reporter, "node_heartbeat", err)
	} else if err != nil {
		return err
	} else if err := w.apply(answer); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	w.cancel, w.done = cancel, make(chan struct{})
	go w.run(workerCtx)
	return nil
}

func (w *NodeWorker) run(ctx context.Context) {
	defer safego.Report()
	defer close(w.done)
	defer w.drains.Wait() // a drain ends with ctx
	tick := w.Pulse
	if tick == nil {
		ticker := time.NewTicker(w.Interval)
		defer ticker.Stop()
		tick = ticker.C
	}
	// The server hears that the node is ready at once, not one interval later, because ready
	// callers wait for it.
	readied := w.Manager.Readied()
	var at time.Time
	var ok bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-readied:
			readied = nil
			at = w.now()
		case at, ok = <-tick:
			if !ok {
				return
			}
		}
		if at.Before(w.refusedUntil) {
			continue
		}
		err := w.heartbeat(ctx, at)
		if errors.Is(err, control.ErrNodeRefused) || errors.Is(err, control.ErrCredentialRefused) {
			w.refused(ctx, err, at)
		} else {
			w.refusedWait, w.refusedUntil = 0, time.Time{}
		}
		w.recordError(ctx, err)
	}
}

func (w *NodeWorker) heartbeat(ctx context.Context, at time.Time) error {
	observation := w.Manager.Observation(w.Registration.NodeID, w.Registration.ProcessEpoch, at)
	// shortcut: references of a heartbeat that fails are dropped (bounded, still in the edge log), not re-queued.
	for _, page := range telemetry.TakeErrorPages() {
		observation.ErrorPages = append(observation.ErrorPages, control.ErrorPageReference{Reference: page.Reference, Status: page.Status})
	}
	for hostname, count := range telemetry.TakeRefusals() {
		observation.Refusals = append(observation.Refusals, control.HostRefusals{Hostname: hostname, Count: count})
	}
	if w.Metrics != nil {
		observation.Metrics = w.Metrics(at)
	}
	answer, err := w.Sink.Heartbeat(ctx, observation)
	if errors.Is(err, control.ErrUpdateRequired) {
		reason := ""
		var failure *control.RequestFailure
		if errors.As(err, &failure) {
			_, reason = failure.DiagnosticResponse()
		}
		slog.Warn("update_required", "message", control.ErrUpdateRequired.Error(), "server", reason)
	}
	if errors.Is(err, control.ErrNodeObservationStale) {
		answer, err = w.Manager.RegisterAndHeartbeat(ctx, w.Sink, w.Registration, at)
	}
	if err != nil {
		return err
	}
	if observation.Ready && w.Ready != nil {
		w.readyOnce.Do(func() { close(w.Ready) })
	}
	w.drainOrder(ctx, answer.DrainDeadline, at)
	return w.apply(answer)
}

// drainOrder sends the goaway once for each standing order; an answer with no deadline (Resume) clears it.
func (w *NodeWorker) drainOrder(ctx context.Context, deadline *int64, at time.Time) {
	if deadline == nil {
		w.drained = 0
		return
	}
	if w.Drain == nil || w.drained == *deadline || !time.Unix(*deadline, 0).After(at) {
		return
	}
	w.drained = *deadline
	w.drains.Add(1)
	go func() {
		defer w.drains.Done()
		w.Drain(ctx, time.Unix(*deadline, 0))
	}()
}

func (w *NodeWorker) apply(answer control.NodeAnswer) error {
	if w.OnAnswer == nil {
		return nil
	}
	return w.OnAnswer(answer)
}

func (w *NodeWorker) recordError(ctx context.Context, err error) {
	w.mu.Lock()
	w.lastErr = err
	w.mu.Unlock()
	observeWorkerFailure(ctx, w.Reporter, "node_heartbeat", err)
}

// maxRefusedWait caps the backoff of a refused node: a node held out (retired, region disabled, endpoint changed)
// asks about once an hour, not every interval; a refusal that ends (a claim completing just after pbh started the
// runtime, a region enabled again) is picked up without a restart.
const maxRefusedWait = time.Hour

// maxCredentialWait is the cap for a refused credential: every other background request waits for the heartbeat then
// (control.HTTPClient.heldRequest), so a credential the server accepts again must be noticed soon.
const maxCredentialWait = 30 * time.Second

// refused holds heartbeats back after a refusal, for a wait that doubles per refusal, from one interval up to
// maxRefusedWait, or maxCredentialWait when it is the credential. The caller records the error.
func (w *NodeWorker) refused(ctx context.Context, err error, at time.Time) {
	longest := maxRefusedWait
	if errors.Is(err, control.ErrCredentialRefused) {
		longest = maxCredentialWait
	}
	w.refusedWait = min(max(2*w.refusedWait, w.Interval, time.Second), longest)
	w.refusedUntil = at.Add(w.refusedWait)
	slog.ErrorContext(ctx, "edge node refused; asking again later", "node_id", w.Registration.NodeID, "retry_in", w.refusedWait.String(), "error", err.Error())
}

func (w *NodeWorker) LastError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

func (w *NodeWorker) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if !w.refusedUntil.IsZero() { // run has ended: a refused node's last heartbeat is only refused again
		return nil
	}
	_, err := w.Sink.Heartbeat(ctx, w.Manager.Observation(w.Registration.NodeID, w.Registration.ProcessEpoch, w.now()))
	return err
}

func (w *NodeWorker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now().UTC()
}

type RouteWorker struct {
	// Unavailable, when set, receives the hostnames of route groups whose probe failed.
	Unavailable *route.UnavailableHosts
	Reporter    *reporting.Reporter
	// Quiet, when set, reports a process that is not the reporting one (control.HTTPClient.Silent): its reconcile
	// failures are not reported.
	Quiet func() bool
	// Registry owns the canonical durable HTTP generation. Legacy helper and
	// retained temporary tunnel assignments use LegacyRegistry so a successful empty
	// canonical snapshot cannot erase their independent ownership.
	Registry                   *route.Registry
	LegacyRegistry             *route.Registry
	Source                     control.RouteSource
	Observer                   control.RouteObserver
	InvalidateIngressAuthority func()
	State                      *node.State
	NodeID                     string
	// ProcessEpoch fences desired assignments and observations to this exact
	// edge process. Canonical tunnel assignments must never be applied by an
	// old process instance.
	ProcessEpoch string
	// Carrier is the only readiness/forwarding boundary for durable tunnel
	// routes. It opens authenticated connector-v1 streams; it must not dial a
	// host-local origin address.
	Carrier RouteCarrier
	// PublicTCP owns server-reserved sockets and participates in readiness.
	PublicTCP PublicTCPRouteBinder
	// DurableAdmissions is the edge's authenticated connector admission
	// authority. It is replaced from the complete server snapshot before a
	// staged route is probed, so a carrier cannot be selected from route data
	// alone.
	DurableAdmissions interface {
		Replace([]datacarrier.DurableAdmission, time.Time) error
	}
	AccessorSource interface {
		PrivateAccessCarrierAdmissions(context.Context, string, string) ([]control.PrivateAccessCarrierAdmission, error)
	}
	AccessorAdmissions interface {
		Replace([]datacarrier.DurableAdmission, time.Time) error
	}
	Interval time.Duration
	Pulse    <-chan time.Time
	// Wake runs a reconcile now, at most one per routeWakeGap (a carrier connected).
	Wake <-chan struct{}
	// TunnelWake does the same when the endpoint pull saw a tunnel assignment change.
	TunnelWake <-chan struct{}
	// NodeReady, when set, holds the accessor admission pull until the server has recorded this
	// process as ready (NodeWorker.Ready), then reconciles at once: it refuses that pull from an
	// unready node. Routes themselves do not wait.
	NodeReady <-chan struct{}
	// Ready must probe the complete candidate generation, including its edge
	// and origin paths, before the generation is promoted. It is required for
	// the canonical config-generation contract; legacy assignments continue to
	// use the existing atomic snapshot path until that contract is available.
	// Certificates gates managed HTTP publication on locally activated TLS material.
	Certificates CertificateSource
	Ready        func(context.Context, []route.RouteRule) error
	DrainTimeout time.Duration

	mu                             sync.Mutex
	cancel                         context.CancelFunc
	done                           chan struct{}
	admitted                       chan struct{} // closed once the first pass installed the route and accessor admissions (Admitted)
	routesAdmitted                 bool
	accessorAdmitted               bool
	starting                       bool
	probePending                   bool         // this reconcile found a route its carrier does not serve yet (pending or a cut probe stream)
	reconciles                     atomic.Int64 // reconciles run (route_probe_retry log; tests)
	lastErr                        error
	canonicalSet                   bool
	canonicalHash                  [sha256.Size]byte
	canonicalGeneration            uint64
	canonicalPendingGeneration     uint64
	canonicalPendingAdmissions     bool
	canonicalPendingAdmissionsHash [sha256.Size]byte
	canonicalAssignments           []control.RouteAssignment
	canonicalPendingDetached       []control.RouteAssignment
	canonicalPublicationPending    bool
	canonicalReportedAt            time.Time            // the last report of every served assignment (reportReady)
	replacedUntil                  map[string]time.Time // when each replaced worker's grace ends, by assignment and session
	refused                        refusals
}

// RouteCarrier is implemented by the edge's authenticated carrier registry.
// ProbeRoutes is called before a complete generation is promoted and
// OpenRouteStream is used by the gateway transport after the route is active.
// Keeping both operations on one boundary prevents readiness from being a
// synthetic control-plane ping.
type RouteCarrier interface {
	ProbeRoutes(context.Context, []route.RouteRule) error
}

// PrivateRouteCarrier is the optional access-only probe boundary. Private TCP
// assignments are retained in the durable admission registry but deliberately
// never enter the HTTP GenerationRegistry.
type PrivateRouteCarrier interface {
	ProbePrivateRoutes(context.Context, []route.RouteRule) error
}

// PublicTCPRouteBinder binds server-reserved listener identities before the
// worker acknowledges the assignment as ready.
type PublicTCPRouteBinder interface {
	PrepareTCPRoutes(context.Context, []route.RouteRule) error
}

func (w *RouteWorker) Start(ctx context.Context) error {
	w.mu.Lock()
	if ctx == nil || w.Registry == nil || w.Source == nil || w.State == nil || w.NodeID == "" || (w.Pulse == nil && w.Interval <= 0) || w.done != nil || w.starting {
		w.mu.Unlock()
		return ErrWorkerInvalid
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.cancel, w.done, w.starting = cancel, done, true
	w.mu.Unlock()

	err := w.reconcile(workerCtx)
	if err != nil && transientControlUnavailable(err) && workerCtx.Err() == nil {
		// A transient control outage is a valid degraded startup. The worker
		// remains alive and retries on its configured pulse/ticker. So are tunnels that
		// wait (routesWaiting), such as for a certificate: a replacement edge takes no certificate steps before it has
		// taken over (CertificateDistributionWorker.Pause).
	} else if err != nil {
		// Invalid local state and canceled startup are terminal. Publish the
		// result before releasing a concurrent Shutdown waiter, then close the
		// reserved lifecycle channel because no run goroutine was started.
		w.mu.Lock()
		w.lastErr = err
		w.starting = false
		w.cancel = nil
		w.done = nil
		w.mu.Unlock()
		close(done)
		cancel()
		return err
	}
	if workerCtx.Err() != nil {
		err = workerCtx.Err()
		w.mu.Lock()
		w.lastErr = err
		w.starting = false
		w.cancel = nil
		w.done = nil
		w.mu.Unlock()
		close(done)
		cancel()
		return err
	}
	w.mu.Lock()
	w.lastErr = err
	w.starting = false
	if err == nil {
		w.State.SetControlAvailable(true)
	}
	w.mu.Unlock()
	go w.run(workerCtx)
	return nil
}

// routeWakeGap bounds wake reconciles (each pulls accessor admissions from
// control) to four a second however fast carriers connect.
const routeWakeGap = 250 * time.Millisecond

func (w *RouteWorker) run(ctx context.Context) {
	defer safego.Report()
	defer close(w.done)
	tick := w.Pulse
	if tick == nil {
		ticker := time.NewTicker(w.Interval)
		defer ticker.Stop()
		tick = ticker.C
	}
	nodeReady := w.NodeReady
	// A new tunnel's wake reaches every edge before its machine serves the route, so that reconcile finds the route
	// carrier-pending and, without a retry, waits a whole control tick (`pb tunnel create --wait` 7-16 s). Only a
	// TunnelWake starts a re-probe series (250 ms, 500 ms, ... while the route stays pending, up to Interval); a
	// TunnelWake during a series, or within one Interval after a series ended still pending (the tick covers it), is
	// absorbed. Carrier connects (Wake, ~40 after an edge restart) never start or restart a series: doing that kept a
	// restarted edge reconciling every 250-500 ms and timed out its observations (edge .23 gate, e6f0122a4).
	var retry <-chan time.Time
	var retryDelay time.Duration
	var cooldownUntil time.Time
	retryCap := w.Interval
	if retryCap <= 0 {
		retryCap = 2 * time.Second
	}
	settle := func() { // after any reconcile: a route no longer pending ends the series
		if !w.probePending {
			retry, retryDelay, cooldownUntil = nil, 0, time.Time{}
		}
	}
	arm := func(start bool) {
		retry = nil
		if start {
			retryDelay = 0
		}
		if !w.probePending {
			retryDelay, cooldownUntil = 0, time.Time{}
			return
		}
		retryDelay = max(routeProbeRetry, 2*retryDelay)
		if retryDelay > retryCap {
			retryDelay, cooldownUntil = 0, time.Now().Add(retryCap)
			return
		}
		retry = time.After(retryDelay)
		slog.Info("route_probe_retry", "delay", retryDelay.String(), "reconciles", w.reconciles.Load())
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-nodeReady:
			nodeReady = nil
			w.recordReconcile(ctx, w.reconcile(ctx))
			settle()
		case _, ok := <-tick:
			if !ok {
				return
			}
			w.recordReconcile(ctx, w.reconcile(ctx))
			settle()
		case <-retry:
			w.recordReconcile(ctx, w.reconcile(ctx))
			arm(false)
		case <-w.Wake:
			if !w.wakeReconcile(ctx) {
				return
			}
			settle()
		case <-w.TunnelWake:
			if retry != nil || time.Now().Before(cooldownUntil) {
				slog.Info("route_tunnel_wake", "absorbed", true)
				continue // the scheduled re-probe or the next tick pulls this change
			}
			slog.Info("route_tunnel_wake", "absorbed", false)
			if !w.wakeReconcile(ctx) {
				return
			}
			arm(true)
		}
	}
}

// routeProbeRetry is the first re-probe of a route a TunnelWake found carrier-pending.
const routeProbeRetry = 250 * time.Millisecond

// wakeReconcile reconciles now and holds off the next wake for routeWakeGap; false once ctx is done.
func (w *RouteWorker) wakeReconcile(ctx context.Context) bool {
	w.recordReconcile(ctx, w.reconcile(ctx))
	select {
	case <-ctx.Done():
		return false
	case <-time.After(routeWakeGap):
		return true
	}
}

func (w *RouteWorker) recordReconcile(ctx context.Context, err error) {
	// A transient control outage must not withdraw this process's ready
	// registration. The control endpoints intentionally reject unready nodes,
	// so doing that would turn a short outage into a permanent startup loop.
	// Non-transient failures still make the node unavailable until a successful
	// reconcile proves the local state safe again.
	// Tunnels that wait are no fault of the node either, even when nothing else is served: the server gives no certificate
	// to a node that is not ready, so one that waits for its certificate would wait for ever.
	_, waiting := err.(routesWaiting) // joined with another failure, that one decides
	if err == nil || waiting || !transientControlUnavailable(err) {
		w.State.SetControlAvailable(err == nil || waiting)
	}
	// Publish the diagnostic only after the readiness projection has been
	// updated. Callers use LastError as the completion fence for a reconcile;
	// publishing it first would let them observe the failure while the node
	// still reported Ready, and made a failed replacement look successful.
	w.mu.Lock()
	w.lastErr = err
	w.mu.Unlock()
	if err != nil && !errors.Is(err, control.ErrCredentialRefused) { // the node worker logs that, on its backoff
		slog.Warn("route_reconcile_failed", "error", err.Error())
	}
	// Routes and temporary tunnels served here go stale or missing while this fails: one exception per streak, not per pass. A
	// sole control request failure is the control client's streak (ControlFailure), observed here only.
	if err == nil {
		w.Reporter.RecoverStreak("", "route_reconcile")
	} else if reportRouteReconcileFailure(ctx, err, w.Quiet != nil && w.Quiet()) && w.Reporter != nil {
		if httpOwnedFailure(err) {
			w.Reporter.ObserveFailure(ctx, "route_reconcile", err)
		} else {
			w.Reporter.FailStreak(ctx, "", "route_reconcile", err)
		}
	}
}

// reportRouteReconcileFailure is false once the worker's own context is done or this process is quiet (it released
// to its replacement, or has not taken over yet): a control request cut by a process's own handover and shutdown is
// not a control failure. The old the test host edge logged control_unavailable on carrier-admissions 0.145 s before its
// shutdown even with the context check, because the handover release (and the drain that follows) comes before
// the workers' context is cancelled; the deploy gate counted it.
func reportRouteReconcileFailure(ctx context.Context, err error, quiet bool) bool {
	return err != nil && ctx.Err() == nil && !quiet
}

// transientControlUnavailable reports whether every leaf of a possibly joined
// error is the typed control-plane outage. This keeps local validation and
// readiness failures terminal while allowing independent route/accessor pulls
// to fail together during a control rollout.
func transientControlUnavailable(err error) bool {
	if err == nil {
		return false
	}
	pending := []error{err}
	seen := make(map[error]bool)
	for count := 0; len(pending) > 0 && count < 32; count++ {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current == nil {
			return false
		}
		if _, waiting := current.(routesWaiting); waiting || current == control.ErrControlUnavailable {
			continue
		}
		value := reflect.ValueOf(current)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			return false
		}
		if value.Type().Comparable() {
			if seen[current] {
				return false
			}
			seen[current] = true
		}
		// The transport category owns whether an attempt is unavailable; its
		// retained network cause is evidence, not an independent local failure.
		if request, ok := current.(*control.RequestFailure); ok {
			if request.Err != control.ErrControlUnavailable {
				return false
			}
			continue
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 || len(children) > 32-len(pending) {
				return false
			}
			pending = append(pending, children...)
		case interface{ Unwrap() error }:
			pending = append(pending, wrapped.Unwrap())
		default:
			return false
		}
	}
	return len(pending) == 0
}

func (w *RouteWorker) LastError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

// Admitted is closed once the first reconcile has installed this process's carrier admissions for its routes (the
// durable tunnel carriers) and for private access: a replacement edge process takes over only after that, or it
// refuses a known machine's carrier as unknown_machine until its first route snapshot is applied.
func (w *RouteWorker) Admitted() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.admitted == nil {
		w.admitted = make(chan struct{})
	}
	return w.admitted
}

// noteAdmitted records one half of the first pass and closes Admitted when both are in.
func (w *RouteWorker) noteAdmitted(routes, accessor bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routesAdmitted = w.routesAdmitted || routes
	w.accessorAdmitted = w.accessorAdmitted || accessor
	if !w.routesAdmitted || !w.accessorAdmitted {
		return
	}
	if w.admitted == nil {
		w.admitted = make(chan struct{})
	}
	select {
	case <-w.admitted:
	default:
		close(w.admitted)
	}
}

func (w *RouteWorker) reconcile(ctx context.Context) error {
	if w.AccessorSource != nil || w.AccessorAdmissions != nil {
		if w.AccessorSource == nil || w.AccessorAdmissions == nil {
			return route.ErrInvalid
		}
	}

	w.reconciles.Add(1)
	w.probePending = false
	routeErr := w.reconcileRoutes(ctx)
	accessorErr := w.reconcileAccessor(ctx)
	if routeErr == nil {
		return accessorErr
	}
	if accessorErr == nil {
		return routeErr
	}
	return errors.Join(routeErr, accessorErr)
}

func (w *RouteWorker) reconcileAccessor(ctx context.Context) error {
	if w.AccessorSource == nil && w.AccessorAdmissions == nil {
		w.noteAdmitted(false, true)
	}
	if w.AccessorSource != nil || w.AccessorAdmissions != nil {
		if w.AccessorSource == nil || w.AccessorAdmissions == nil {
			return route.ErrInvalid
		}
		if w.NodeReady != nil {
			select {
			case <-w.NodeReady:
			default:
				return nil
			}
		}
		values, err := w.AccessorSource.PrivateAccessCarrierAdmissions(ctx, w.NodeID, w.ProcessEpoch)
		if err != nil {
			return err
		}
		mapped, leftOut, cause := privateAdmissions(values, w.NodeID, w.ProcessEpoch, time.Now().UTC())
		if len(leftOut) != 0 && len(mapped) == 0 {
			return cause // not one bad entry (this node's clock or carrier certificate): what the edge holds stays
		}
		var refused *datacarrier.AdmissionsLeftOut
		if err = w.AccessorAdmissions.Replace(mapped, time.Now().UTC()); errors.As(err, &refused) {
			leftOut, cause = append(leftOut, refused.RouteIDs...), errors.Join(cause, err)
		} else if err != nil {
			return err
		}
		w.refused.report(ctx, w.Reporter, "tunnel_admission", "private_connections_left_out", leftOut, cause)
		w.noteAdmitted(false, true)
	}
	return nil
}

// privateAdmissions returns the admissions this edge can take, and the routes of those it leaves out: one it finds invalid,
// or several for one route of one connection, of which it cannot tell the right one.
func privateAdmissions(values []control.PrivateAccessCarrierAdmission, nodeID, processEpoch string, now time.Time) (taken []datacarrier.DurableAdmission, leftOut []string, cause error) {
	type place struct {
		identity datacarrier.Identity
		routeID  string
	}
	count := make(map[place]int, len(values))
	for _, value := range values {
		a := control.PrivateAccessCarrierDurable(value)
		count[place{a.Identity, a.RouteID}]++
	}
	for _, value := range values {
		a := control.PrivateAccessCarrierDurable(value)
		err := control.ValidatePrivateAccessCarrierAdmission(value, nodeID, processEpoch, now)
		if err == nil && count[place{a.Identity, a.RouteID}] > 1 {
			err = control.ErrControlUnavailable
		}
		if err != nil {
			leftOut, cause = append(leftOut, value.RouteID), err
			continue
		}
		taken = append(taken, a)
	}
	return taken, leftOut, cause
}

func (w *RouteWorker) reconcileRoutes(ctx context.Context) error {
	var (
		desired   []control.RouteAssignment
		canonical bool
		snapshot  control.RouteSnapshot
		err       error
	)
	if source, ok := w.Source.(control.RouteSnapshotSource); ok {
		snapshot, err = source.DesiredRouteSnapshot(ctx, w.NodeID, w.ProcessEpoch)
		if err != nil {
			if !errors.Is(err, control.ErrRouteSnapshotMoved) {
				w.canonicalReportedAt = time.Time{} // the server was away or restarted: tell it everything once
			}
			return err
		}
		if !snapshot.Complete && snapshot.Canonical {
			return route.ErrInvalid
		}
		desired, canonical = snapshot.Routes, snapshot.Canonical
	} else {
		desired, err = w.Source.DesiredRoutes(ctx, w.NodeID)
		if err != nil {
			return err
		}
		for _, assignment := range desired {
			if isCanonicalAssignment(assignment) || assignment.ConfigGeneration != 0 {
				canonical = true
				break
			}
		}
	}
	if !canonical {
		w.noteAdmitted(true, false) // nothing durable to admit
	}
	if canonical {
		// A canonical assignment is not safe to activate without both an
		// authenticated carrier/readiness source and the control-plane ACK
		// boundary. Legacy callbacks cannot establish the durable assignment
		// ownership contract by themselves.
		if w.ProcessEpoch == "" || w.Carrier == nil && w.Ready == nil || w.Observer == nil {
			return route.ErrGenerationNotReady
		}
		var selectedAssignments []control.RouteAssignment
		var refused []control.RouteAssignment
		desired, selectedAssignments, refused = selectCanonicalAssignments(desired, w.NodeID, w.ProcessEpoch)
		refusedIDs := make([]string, 0, len(refused))
		for _, assignment := range refused {
			refusedIDs = append(refusedIDs, assignment.RouteID)
		}
		w.refused.report(ctx, w.Reporter, "route_refused", "routes_left_out", refusedIDs, route.ErrInvalid)
		if w.DurableAdmissions == nil {
			return route.ErrGenerationNotReady
		}
		if err := w.flushCanonicalDetached(ctx); err != nil {
			return err
		}
		// An assignment that was never in the local matcher has no application
		// stream leases to drain. A failed unrelated candidate must not prevent
		// its exact withdrawal acknowledgement after restart or failed startup.
		published := make(map[string]bool, len(w.canonicalAssignments))
		for _, assignment := range w.canonicalAssignments {
			published[assignment.AssignmentID] = true
		}
		for _, assignment := range desired {
			if isCanonicalAssignment(assignment) && assignment.State == "draining" && !published[assignment.AssignmentID] {
				w.canonicalPendingDetached = mergeCanonicalAssignments(w.canonicalPendingDetached, []control.RouteAssignment{assignment})
			}
		}
		if err := w.flushCanonicalDetached(ctx); err != nil {
			return err
		}
		// An audience or policy-generation replacement cannot retain the old
		// matcher generation while it probes the replacement. Fence the old
		// route first, canceling its stream leases and acknowledging detach only
		// after those leases have released.
		if err := w.fenceChangedViewerPolicy(ctx, desired, selectedAssignments, refused); err != nil {
			return err
		}
		// A complete snapshot can contain assignments for several tunnels. A
		// carrier failure is scoped to the tunnel that owns the failed
		// assignment. Resolve each tunnel independently so a ready tunnel can
		// still be published while another tunnel keeps its LKG (or remains
		// pending when it has no LKG yet).
		candidateHash := canonicalRouteHash(slices.Concat(selectedAssignments, refused))
		probeCandidate := !w.canonicalSet || candidateHash != w.canonicalHash || !w.Registry.HasActiveGeneration()
		// Carrier probing is authenticated by the durable admission authority.
		// Install the exact candidate/LKG pending set before opening any probe
		// stream, otherwise a healthy carrier is incorrectly reported as missing
		// during the first reconcile after a control update.
		if probeCandidate && len(selectedAssignments) != 0 && (!w.canonicalPendingAdmissions || w.canonicalPendingAdmissionsHash != candidateHash) {
			admissions, admissionErr := w.pendingAdmissions(selectedAssignments, w.canonicalAssignments, desired)
			if admissionErr != nil {
				return admissionErr
			}
			if err := w.admit(ctx, admissions); err != nil {
				return err
			}
			w.canonicalPendingAdmissions = true
			w.canonicalPendingAdmissionsHash = candidateHash
		}
		w.noteAdmitted(true, false) // the candidate and last-known-good admissions are installed (or there are none)
		activeAssignments := append([]control.RouteAssignment(nil), selectedAssignments...)
		readyAssignments := append([]control.RouteAssignment(nil), selectedAssignments...)
		var probeFailures []error
		var failedAssignments []control.RouteAssignment
		if probeCandidate {
			activeAssignments, readyAssignments, probeFailures, failedAssignments = w.resolveCanonicalGroups(ctx, selectedAssignments, w.canonicalAssignments)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if w.Unavailable != nil {
				hosts := make([]string, 0, len(failedAssignments))
				for _, a := range failedAssignments {
					// A route that failed to take a change (an address move staging its new name) keeps serving its
					// last-known-good rule: only a host nothing serves is reported unavailable.
					if _, serving := w.Registry.Match(a.PublicHost, "/"); serving == nil {
						continue
					}
					hosts = append(hosts, a.PublicHost)
				}
				w.Unavailable.Replace(hosts)
			}
			// A failed remaining group must not retain routes withdrawn from
			// this complete snapshot. Publish their removal before retrying it.
			if len(selectedAssignments) != 0 && len(activeAssignments) == 0 && len(probeFailures) != 0 && len(w.canonicalAssignments) == 0 {
				return probeFailure(probeFailures)
			}
		}
		supersededSelection := append(append([]control.RouteAssignment(nil), activeAssignments...), failedAssignments...)
		supersededAssignments := canonicalSupersededAssignments(desired, supersededSelection)
		httpAssignments, _, _ := splitCanonicalAssignments(activeAssignments)
		rules := append(CanonicalRouteRules(httpAssignments), refusalRules(refused, httpAssignments)...)
		sortRouteRules(rules)
		contentHash := canonicalRouteHash(slices.Concat(activeAssignments, refused))
		localGeneration := w.canonicalGeneration
		changed := !w.canonicalSet || contentHash != w.canonicalHash || !w.Registry.HasActiveGeneration()
		if changed {
			// Never the number of a generation staged before: a retry's rules can differ in what the hash leaves out (the
			// observed state), and the registry refuses other rules under the same number.
			localGeneration = max(localGeneration, w.canonicalPendingGeneration) + 1
			for index := range rules {
				rules[index].Generation = localGeneration
			}
			if err := w.Registry.StageGeneration(localGeneration, rules); err != nil {
				return err
			}
			w.refused.report(ctx, w.Reporter, "route_refused", "routes_in_conflict", route.Ties(rules), route.ErrMatchConflict)
			w.canonicalPendingGeneration = localGeneration
			// Keep the last-known-good active assignment authorized while a
			// replacement is staged and probed. The matcher still serves the old
			// generation until the exact ready observation is accepted, so dropping
			// its admission at this point would make existing LKG routes fail
			// closed for new streams even though they remain authoritative.
			// Keep an already-installed pending set across retries. The durable
			// admission registry fences lower assignment generations, so replaying
			// an older LKG row after a staged row has been recorded is rejected by
			// design. A new pending set is installed only when the previous one has
			// not yet crossed that fence.
			if len(selectedAssignments) != 0 && !w.canonicalPendingAdmissions {
				admissions, admissionErr := w.pendingAdmissions(selectedAssignments, w.canonicalAssignments, desired)
				if admissionErr != nil {
					return admissionErr
				}
				if err := w.admit(ctx, admissions); err != nil {
					return err
				}
				w.canonicalPendingAdmissions = true
				w.canonicalPendingAdmissionsHash = candidateHash
			}
			// Prepared grants exact candidate authority without claiming that the
			// local matcher is published. Ready is confirmed after publication.
			observedAssignments := activeAssignments
			if len(probeFailures) != 0 {
				observedAssignments = readyAssignments
			}
			// Only what changed: the server takes a prepared route as not ready, so the others would lose their visitors.
			fresh := changedCanonicalAssignments(w.canonicalAssignments, observedAssignments)
			if err := w.Observer.ObserveRoutes(ctx, w.NodeID, canonicalRouteObservations(fresh, "prepared")); err != nil {
				return err
			}
			// Server authority is committed before publication. Fence any cache
			// populated before that ACK before making this generation selectable.
			if w.InvalidateIngressAuthority != nil {
				w.InvalidateIngressAuthority()
			}
			if err := w.Registry.MarkGenerationReady(localGeneration); err != nil {
				return err
			}
			drainErr := w.Registry.ActivateGeneration(ctx, localGeneration, w.DrainTimeout)
			if drainErr != nil && !errors.Is(drainErr, route.ErrDrainTimeout) {
				return drainErr
			}
			// Promotion is now complete. Retire the prior admission so future
			// requests cannot select the drained connector, while streams that
			// were already established continue under their stream lifetime.
			activeAdmissions, activeAdmissionErr := CanonicalDurableAdmissions(activeAssignments)
			if len(probeFailures) != 0 {
				activeAdmissions, activeAdmissionErr = w.pendingAdmissions(selectedAssignments, activeAssignments, desired)
			}
			if activeAdmissionErr != nil {
				return activeAdmissionErr
			}
			if err := w.admit(ctx, activeAdmissions); err != nil {
				return err
			}
			w.canonicalPendingAdmissions = len(probeFailures) != 0
			if w.canonicalPendingAdmissions {
				w.canonicalPendingAdmissionsHash = candidateHash
			}
			w.canonicalGeneration, w.canonicalHash, w.canonicalSet = localGeneration, contentHash, true
			w.canonicalPendingDetached = mergeCanonicalAssignments(
				detachedCanonicalAssignments(w.canonicalAssignments, activeAssignments), supersededAssignments,
			)
			w.canonicalAssignments = append([]control.RouteAssignment(nil), activeAssignments...)
			all := w.canonicalPublicationPending
			w.canonicalPublicationPending = true
			if err := w.reportReady(ctx, observedAssignments, fresh, all); err != nil {
				return err
			}
			if err := w.flushCanonicalDetached(ctx); err != nil {
				return err
			}
		}
		if !changed {
			if len(probeFailures) != 0 {
				// Keep both the LKG and any staged candidate while a failed tunnel
				// is retried. Its route is not in the active matcher until it is
				// ready, but dropping the candidate here loses the durable retry
				// context and can make an LKG replacement fail closed.
				if !w.canonicalPendingAdmissions {
					admissions, admissionErr := w.pendingAdmissions(selectedAssignments, w.canonicalAssignments, desired)
					if admissionErr != nil {
						return admissionErr
					}
					if err := w.admit(ctx, admissions); err != nil {
						return err
					}
					w.canonicalPendingAdmissions = true
					w.canonicalPendingAdmissionsHash = candidateHash
				}
			}
			if len(probeFailures) == 0 {
				admissions, admissionErr := CanonicalDurableAdmissions(activeAssignments)
				if admissionErr != nil {
					return admissionErr
				}
				if err := w.admit(ctx, admissions); err != nil {
					return err
				}
			}
			w.canonicalPendingDetached = mergeCanonicalAssignments(w.canonicalPendingDetached, supersededAssignments)
			if err := w.flushCanonicalDetached(ctx); err != nil {
				return err
			}
			if len(probeFailures) != 0 && len(readyAssignments) == 0 {
				return probeFailure(probeFailures)
			}
			observedAssignments := activeAssignments
			if len(probeFailures) != 0 {
				observedAssignments = readyAssignments
			}
			if err := w.reportReady(ctx, observedAssignments, nil, w.canonicalPublicationPending); err != nil {
				return err
			}
			if err := w.flushCanonicalDetached(ctx); err != nil {
				return err
			}
		}
	}

	// A process-fenced canonical snapshot may contain the retained legacy
	// control_routes projection as well. Keep that projection in its own
	// registry and report its observations independently; canonical activation
	// above must never replace or erase it. For a legacy-only response, desired
	// is unchanged and this remains the original atomic replacement path.
	legacyDesired := desired
	if canonical {
		legacyDesired = make([]control.RouteAssignment, 0, len(desired))
		for _, assignment := range desired {
			if !isCanonicalAssignment(assignment) {
				legacyDesired = append(legacyDesired, assignment)
			}
		}
	}
	legacyRegistry := w.LegacyRegistry
	if legacyRegistry == nil {
		legacyRegistry = w.Registry
	}
	attachments := make([]route.Attachment, 0, len(legacyDesired))
	for _, assignment := range legacyDesired {
		if assignment.NodeID != w.NodeID {
			return route.ErrInvalid
		}
		attachments = append(attachments, route.Attachment{ID: assignment.RouteID, Revision: assignment.Revision, Environment: assignment.Environment, Node: assignment.NodeID, Generation: assignment.Generation, Kind: route.Kind(assignment.Kind), Host: assignment.PublicHost, Target: net.JoinHostPort(assignment.TargetHost, strconv.Itoa(int(assignment.TargetPort))), State: assignment.RouteState, Reason: assignment.RouteReason})
	}
	if err := legacyRegistry.Replace(attachments); err != nil {
		return err
	}
	if w.Observer == nil {
		return nil
	}
	if len(legacyDesired) == 0 {
		return nil
	}
	observations := make([]control.RouteObservation, 0, len(legacyDesired))
	for _, assignment := range legacyDesired {
		observations = append(observations, control.RouteObservation{RouteID: assignment.RouteID, RouteRevision: int64(assignment.Revision), EdgeNodeID: assignment.NodeID, ConnectorGeneration: int64(assignment.Generation)})
	}
	return w.Observer.ObserveRoutes(ctx, w.NodeID, observations)
}

// selectCanonicalAssignments returns the rows of desired this edge can act on and, of those, the serving set. A row that
// fails validation, and a route whose rows contradict each other, are in neither but in refused, so one bad route costs only
// itself and never the generation.
func selectCanonicalAssignments(desired []control.RouteAssignment, nodeID, processEpoch string) (usable, serving, refused []control.RouteAssignment) {
	selected := make(map[string]control.RouteAssignment)
	contradicting := make(map[string]bool)
	for _, assignment := range desired {
		if !isCanonicalAssignment(assignment) {
			// The control endpoint may return legacy helper rows alongside
			// canonical durable assignments. They belong to the legacy owner.
			usable = append(usable, assignment)
			continue
		}
		if validateCanonicalAssignment(assignment, nodeID, processEpoch) != nil || !withdrawnAssignment(assignment) && !matcherTakes(assignment) {
			refused = append(refused, assignment)
			continue
		}
		usable = append(usable, assignment)
		if withdrawnAssignment(assignment) {
			continue // only its identity is needed, to drain and acknowledge it
		}
		selectionKey := assignment.RouteID + "\x00" + assignment.ConnectorID
		current, exists := selected[selectionKey]
		staged, currentStaged := assignment.State == "staged", current.State == "staged"
		switch {
		case !exists, staged && !currentStaged:
			// The staged candidate stays authoritative until its exact ready acknowledgement is accepted.
			selected[selectionKey] = assignment
		case current.AssignmentID != assignment.AssignmentID && staged == currentStaged:
			contradicting[canonicalPolicyRouteKey(assignment)], contradicting[canonicalPolicyRouteKey(current)] = true, true
		}
	}
	policies := make(map[string]control.RouteAssignment, len(selected))
	for _, assignment := range selected {
		key := canonicalPolicyRouteKey(assignment)
		if other, exists := policies[key]; exists && (other.AccessMode != assignment.AccessMode || other.ViewerPolicyGeneration != assignment.ViewerPolicyGeneration) {
			contradicting[key] = true
		}
		policies[key] = assignment
	}
	usable = slices.DeleteFunc(usable, func(a control.RouteAssignment) bool {
		out := isCanonicalAssignment(a) && !withdrawnAssignment(a) && contradicting[canonicalPolicyRouteKey(a)]
		if out {
			refused = append(refused, a)
		}
		return out
	})
	serving = make([]control.RouteAssignment, 0, len(selected))
	for _, assignment := range selected {
		if !contradicting[canonicalPolicyRouteKey(assignment)] {
			serving = append(serving, assignment)
		}
	}
	sort.Slice(serving, func(i, j int) bool {
		if serving[i].RouteID != serving[j].RouteID {
			return serving[i].RouteID < serving[j].RouteID
		}
		return serving[i].AssignmentID < serving[j].AssignmentID
	})
	return usable, serving, refused
}

func withdrawnAssignment(assignment control.RouteAssignment) bool {
	return assignment.State == "draining" || assignment.State == "detached"
}

// matcherTakes reports whether the matcher takes every rule of the assignment (its path prefix and its domains' names):
// one it refuses would stop the whole generation.
func matcherTakes(assignment control.RouteAssignment) bool {
	return !slices.ContainsFunc(CanonicalRouteRules([]control.RouteAssignment{assignment}), func(rule route.RouteRule) bool { return rule.Valid() != nil })
}

// refusalRules hold the addresses of the refused web routes, unless another row of the route is served. A row whose address
// or path cannot be read has none, nor has one without a hostname: it would refuse every name.
func refusalRules(refused, served []control.RouteAssignment) []route.RouteRule {
	var rules []route.RouteRule
	seen := make(map[string]bool)
	for _, assignment := range served {
		seen[assignment.RouteID] = true
	}
	for _, rule := range CanonicalRouteRules(slices.DeleteFunc(slices.Clone(refused), func(a control.RouteAssignment) bool { return withdrawnAssignment(a) || seen[a.RouteID] })) {
		// The name is in the ID: a refused row can name two domains by one ID, and two rules with one ID stop the generation.
		rule = route.RouteRule{ID: strings.Join([]string{"refused", rule.ID, rule.MatchType, rule.Hostname + rule.WildcardSuffix}, " "), RouteID: rule.RouteID, TunnelID: rule.TunnelID, Kind: rule.Kind, MatchType: rule.MatchType, Hostname: rule.Hostname,
			WildcardSuffix: rule.WildcardSuffix, PathPrefix: rule.PathPrefix, Priority: rule.Priority, Target: "refused", DesiredState: rule.DesiredState, Refused: true}
		if rule.Hostname+rule.WildcardSuffix != "" && !seen[rule.ID] && rule.Valid() == nil {
			seen[rule.ID] = true
			rules = append(rules, rule)
		}
	}
	return rules
}

// CanonicalRouteRules builds the matcher rules of the canonical (process-fenced) route assignments.
func CanonicalRouteRules(assignments []control.RouteAssignment) []route.RouteRule {
	// One matcher rule owns public route precedence. Replica assignments for
	// that route remain in DurableAdmissions and are selected by the carrier
	// registry after the matcher has admitted exactly one request.
	byRoute := make(map[string]control.RouteAssignment, len(assignments))
	for _, assignment := range assignments {
		if assignment.Kind != string(route.TunnelHTTPSWSS) {
			continue
		}
		current, exists := byRoute[assignment.RouteID]
		if exists && current.ConnectorID <= assignment.ConnectorID {
			continue
		}
		byRoute[assignment.RouteID] = assignment
	}
	rules := make([]route.RouteRule, 0, len(byRoute)*2)
	for _, assignment := range byRoute {
		hostname := assignment.MatchHostname
		if hostname == "" && assignment.MatchType != route.MatchOneLabelWildcard {
			hostname = assignment.PublicHost
		}
		observedState := assignment.ObservedState
		if observedState == "" {
			observedState = "ready"
		}
		base := route.RouteRule{
			ID: assignment.RouteID, Revision: assignment.Revision, Environment: assignment.Environment,
			RouteID: assignment.RouteID, RouteGeneration: assignment.Revision,
			AccountID: assignment.AccountID, HostID: assignment.HostID, TunnelID: assignment.TunnelID, ResourceID: assignment.ResourceID, ConnectorID: assignment.ConnectorID,
			MachineIdentityPublicKey: assignment.MachineIdentityPublicKey, MachineIdentityThumbprint: assignment.MachineIdentityThumbprint,
			ConnectorSessionID: assignment.ConnectorSessionID, ConnectorProcessGeneration: assignment.ConnectorProcessGeneration,
			ConfigGeneration: assignment.ConfigGeneration, ConfigContentHash: assignment.ConfigContentHash,
			ViewerPolicyGeneration: assignment.ViewerPolicyGeneration,
			AssignmentID:           assignment.AssignmentID, AssignmentGeneration: assignment.AssignmentGeneration,
			ResourceKind: "tunnel", SessionGeneration: assignment.Generation,
			Node: assignment.NodeID, EdgeProcessEpoch: assignment.EdgeProcessEpoch, EdgeFailureDomain: assignment.EdgeFailureDomain,
			Kind: route.Kind(assignment.Kind), MatchType: assignment.MatchType, Hostname: hostname,
			WildcardSuffix: assignment.WildcardSuffix, PathPrefix: assignment.PathPrefix, Priority: assignment.Priority,
			Target: assignment.RouteID, Protocol: assignment.Protocol, OriginScheme: assignment.OriginScheme,
			AccessMode: assignment.AccessMode, Temporary: assignment.Temporary,
			PreserveHost: assignment.PreserveHost, HostOverride: assignment.HostOverride, RewriteRules: edgeRewriteRules(assignment),
			DesiredState: assignment.DesiredState, ObservedState: observedState, Reason: assignment.RouteReason,
		}
		rules = append(rules, base)
		for _, domain := range assignment.DomainBindings {
			alias := base
			alias.ID = assignment.RouteID + "@" + domain.ID
			alias.Target = assignment.RouteID
			alias.Revision = domain.Generation
			alias.MatchType = domain.MatchType
			alias.Hostname = domain.Hostname
			alias.WildcardSuffix = ""
			if domain.MatchType == route.MatchOneLabelWildcard {
				alias.Hostname = ""
				alias.WildcardSuffix = strings.TrimPrefix(domain.Hostname, "*.")
			}
			// A ready binding may be the primary hostname too. Keep one
			// matcher rule so TLS activation cannot introduce an overlap.
			if alias.Hostname == base.Hostname && alias.WildcardSuffix == base.WildcardSuffix &&
				(alias.MatchType == base.MatchType || alias.MatchType == route.MatchExact && base.MatchType == route.MatchManagedExact) {
				continue
			}
			rules = append(rules, alias)
		}
	}
	return rules
}

func canonicalPrivateRouteRules(assignments []control.RouteAssignment) []route.RouteRule {
	rules := make([]route.RouteRule, 0, len(assignments))
	for _, assignment := range assignments {
		if assignment.Kind != string(route.TunnelPrivateTCP) {
			continue
		}
		rules = append(rules, route.RouteRule{
			ID: assignment.RouteID, RouteID: assignment.RouteID, Revision: assignment.Revision, RouteGeneration: assignment.Revision,
			AssignmentID: assignment.AssignmentID, AssignmentGeneration: assignment.AssignmentGeneration,
			AccountID: assignment.AccountID, HostID: assignment.HostID, TunnelID: assignment.TunnelID,
			ConnectorID: assignment.ConnectorID, ConnectorSessionID: assignment.ConnectorSessionID,
			ConnectorProcessGeneration: assignment.ConnectorProcessGeneration, ConfigGeneration: assignment.ConfigGeneration,
			MachineIdentityPublicKey: assignment.MachineIdentityPublicKey, MachineIdentityThumbprint: assignment.MachineIdentityThumbprint,
			ConfigContentHash: assignment.ConfigContentHash, Node: assignment.NodeID, EdgeProcessEpoch: assignment.EdgeProcessEpoch,
			ViewerPolicyGeneration: assignment.ViewerPolicyGeneration,
			EdgeFailureDomain:      assignment.EdgeFailureDomain, Kind: route.TunnelPrivateTCP, Protocol: assignment.Protocol,
			AccessMode: assignment.AccessMode, Target: assignment.RouteID, DesiredState: assignment.DesiredState,
			ObservedState: assignment.ObservedState,
		})
	}
	sortRouteRules(rules)
	return rules
}

func canonicalTCPRouteRules(assignments []control.RouteAssignment) []route.RouteRule {
	rules := make([]route.RouteRule, 0, len(assignments))
	for _, assignment := range assignments {
		if assignment.Kind != string(route.TunnelTCP) && assignment.Kind != string(route.TunnelUDP) && assignment.Kind != string(route.TunnelTLS) {
			continue
		}
		rules = append(rules, route.RouteRule{ID: assignment.RouteID, RouteID: assignment.RouteID, Revision: assignment.Revision, RouteGeneration: assignment.Revision,
			AssignmentID: assignment.AssignmentID, AssignmentGeneration: assignment.AssignmentGeneration, AccountID: assignment.AccountID, HostID: assignment.HostID, TunnelID: assignment.TunnelID,
			ConnectorID: assignment.ConnectorID, ConnectorSessionID: assignment.ConnectorSessionID, ConnectorProcessGeneration: assignment.ConnectorProcessGeneration,
			ConfigGeneration: assignment.ConfigGeneration, ConfigContentHash: assignment.ConfigContentHash, MachineIdentityPublicKey: assignment.MachineIdentityPublicKey,
			MachineIdentityThumbprint: assignment.MachineIdentityThumbprint, Node: assignment.NodeID, EdgeProcessEpoch: assignment.EdgeProcessEpoch,
			EdgeFailureDomain: assignment.EdgeFailureDomain, Kind: route.Kind(assignment.Kind), Protocol: assignment.Protocol, AccessMode: assignment.AccessMode, ViewerPolicyGeneration: assignment.ViewerPolicyGeneration, Target: assignment.RouteID,
			PublicTCPListenerID: assignment.PublicTCPListenerID, PublicTCPPort: assignment.PublicTCPPort, Entry: assignment.Entry,
			DesiredState: assignment.DesiredState, ObservedState: assignment.ObservedState})
	}
	sortRouteRules(rules)
	return rules
}

func splitCanonicalAssignments(assignments []control.RouteAssignment) (httpAssignments, tcpAssignments, privateAssignments []control.RouteAssignment) {
	for _, assignment := range assignments {
		switch assignment.Kind {
		case string(route.TunnelHTTPSWSS):
			httpAssignments = append(httpAssignments, assignment)
		case string(route.TunnelTCP), string(route.TunnelUDP), string(route.TunnelTLS):
			tcpAssignments = append(tcpAssignments, assignment)
		case string(route.TunnelPrivateTCP):
			privateAssignments = append(privateAssignments, assignment)
		}
	}
	return httpAssignments, tcpAssignments, privateAssignments
}

// canonicalAssignmentGroup is the unit of durable route readiness. A
// complete feed can contain routes for many tunnels, but a carrier failure
// only makes the owning tunnel unavailable. Keeping this boundary in the
// worker lets one tunnel activate while another tunnel retains its LKG.
type canonicalAssignmentGroup struct {
	key         string
	assignments []control.RouteAssignment
}

func canonicalAssignmentGroupKey(assignment control.RouteAssignment) string {
	return assignment.AccountID + "\x00" + assignment.TunnelID
}

func canonicalAssignmentGroups(assignments []control.RouteAssignment) []canonicalAssignmentGroup {
	byKey := make(map[string][]control.RouteAssignment)
	for _, assignment := range assignments {
		key := canonicalAssignmentGroupKey(assignment)
		byKey[key] = append(byKey[key], assignment)
	}
	groups := make([]canonicalAssignmentGroup, 0, len(byKey))
	for key, values := range byKey {
		sort.Slice(values, func(i, j int) bool {
			if values[i].RouteID != values[j].RouteID {
				return values[i].RouteID < values[j].RouteID
			}
			return values[i].AssignmentID < values[j].AssignmentID
		})
		groups = append(groups, canonicalAssignmentGroup{key: key, assignments: values})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].key < groups[j].key })
	return groups
}

func (w *RouteWorker) probeCanonicalGroup(ctx context.Context, assignments []control.RouteAssignment) error {
	httpAssignments, tcpAssignments, privateAssignments := splitCanonicalAssignments(assignments)
	httpRules := CanonicalRouteRules(httpAssignments)
	tcpRules := canonicalTCPRouteRules(tcpAssignments)
	privateRules := canonicalPrivateRouteRules(privateAssignments)
	sortRouteRules(httpRules)

	if len(httpRules) != 0 {
		if w.Certificates != nil {
			// The managed names a route serves share its primary's parent domain: a second name there (the new
			// address of a tunnel being moved, published as a domain binding) needs the same certificate before
			// the route counts as ready. A customer's own domain has its own certificate and is not gated here.
			managedParent := make(map[string]string, len(httpRules))
			for _, rule := range httpRules {
				if rule.MatchType == route.MatchManagedExact {
					_, managedParent[rule.RouteID], _ = strings.Cut(rule.Hostname, ".")
				}
			}
			for _, rule := range httpRules {
				if rule.MatchType != route.MatchManagedExact {
					_, parent, _ := strings.Cut(rule.Hostname, ".")
					if want, ok := managedParent[rule.RouteID]; !ok || rule.MatchType != route.MatchExact || rule.ID == rule.RouteID || parent != want {
						continue
					}
				}
				certificate, err := w.Certificates.GetCertificate(&tls.ClientHelloInfo{ServerName: rule.Hostname})
				if err != nil {
					return err
				}
				if !certificateCoversHost(certificate, rule.Hostname) {
					return route.ErrGenerationNotReady
				}
			}
		}
		ready := w.Ready
		if ready == nil {
			if w.Carrier == nil {
				return route.ErrGenerationNotReady
			}
			ready = w.Carrier.ProbeRoutes
		}
		if err := ready(ctx, httpRules); err != nil {
			return err
		}
	}
	if len(tcpRules) != 0 {
		if w.Carrier == nil {
			return route.ErrGenerationNotReady
		}
		if err := w.Carrier.ProbeRoutes(ctx, tcpRules); err != nil {
			return err
		}
		binder := w.PublicTCP
		if binder == nil {
			return route.ErrGenerationNotReady
		}
		if err := binder.PrepareTCPRoutes(ctx, tcpRules); err != nil {
			return err
		}
	}
	if len(privateRules) != 0 {
		privateProbe, ok := w.Carrier.(PrivateRouteCarrier)
		if !ok {
			return route.ErrGenerationNotReady
		}
		if err := privateProbe.ProbePrivateRoutes(ctx, privateRules); err != nil {
			return err
		}
	}
	return nil
}

// resolveCanonicalGroups probes each tunnel independently. Successful
// candidate groups are returned for promotion; a failed group falls back to
// the previous group for that same account/tunnel when one exists. Failures
// are deliberately returned separately so the caller can report a failure
// only when no other candidate group made progress.
func (w *RouteWorker) resolveCanonicalGroups(ctx context.Context, candidates, previous []control.RouteAssignment) (effective, ready []control.RouteAssignment, failures []error, failedAssignments []control.RouteAssignment) {
	previousByKey := make(map[string][]control.RouteAssignment)
	for _, group := range canonicalAssignmentGroups(previous) {
		previousByKey[group.key] = group.assignments
	}
	for _, group := range canonicalAssignmentGroups(candidates) {
		if err := w.probeCanonicalGroup(ctx, group.assignments); err != nil {
			w.probePending = true // pending carrier or a cut probe stream: re-probe now rather than on the next tick
			failures = append(failures, err)
			failedAssignments = append(failedAssignments, group.assignments...)
			if lkg, ok := previousByKey[group.key]; ok {
				effective = append(effective, lkg...)
			}
			continue
		}
		effective = append(effective, group.assignments...)
		ready = append(ready, group.assignments...)
	}
	if len(failures) != 0 && len(ready) != 0 && w.Reporter != nil {
		for _, failure := range failures {
			if !errors.Is(failure, edgehttp.ErrDataCarrierRouteUnavailable) {
				w.Reporter.ObserveFailure(ctx, "route_group_probe", failure)
			}
		}
	}
	sort.Slice(effective, func(i, j int) bool {
		if effective[i].RouteID != effective[j].RouteID {
			return effective[i].RouteID < effective[j].RouteID
		}
		return effective[i].AssignmentID < effective[j].AssignmentID
	})
	sort.Slice(ready, func(i, j int) bool {
		if ready[i].RouteID != ready[j].RouteID {
			return ready[i].RouteID < ready[j].RouteID
		}
		return ready[i].AssignmentID < ready[j].AssignmentID
	})
	return effective, ready, failures, failedAssignments
}

// probeFailure returns the probe failures that are reconcile failures. A route
// whose exact carrier has not connected to this edge process yet (every edge
// restart, a machine that is offline) is pending: it stays on the unavailable
// page, is probed again next reconcile, and must not mark control unavailable.
func probeFailure(failures []error) error {
	var failed []error
	for _, failure := range failures {
		if !errors.Is(failure, edgehttp.ErrDataCarrierRouteUnavailable) {
			failed = append(failed, failure)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return routesWaiting{errors.Join(failed...)}
}

// routesWaiting is why none of the tunnels here can be served yet: a certificate not here, a port another program holds.
// It is logged and reported as a failed reconcile, but the edge starts and stays ready for every other tunnel.
type routesWaiting struct{ error }

func (e routesWaiting) Unwrap() error { return e.error }

func isCanonicalAssignment(assignment control.RouteAssignment) bool {
	return assignment.Canonical || assignment.AssignmentID != "" || assignment.Kind == string(route.TunnelHTTPSWSS) || assignment.Kind == string(route.TunnelTCP) || assignment.Kind == string(route.TunnelUDP) || assignment.Kind == string(route.TunnelTLS) || assignment.Kind == string(route.TunnelPrivateTCP) || assignment.ConfigContentHash != ""
}

// canonicalPendingAdmissionAssignments returns the candidate set needed while
// a generation is being staged. A complete server snapshot can contain both
// the currently active assignment and a newer staged replacement for the same
// route. The matcher keeps the active generation authoritative until the
// ready observation is durably accepted, so the old active identity must stay
// in the carrier authorizer during that window as well. Once promotion
// succeeds the caller replaces the registry with activeAssignments only.
func canonicalPendingAdmissionAssignments(candidate, previous, desired []control.RouteAssignment) []control.RouteAssignment {
	result := append([]control.RouteAssignment(nil), candidate...)
	selected := make(map[string]control.RouteAssignment, len(result))
	for _, assignment := range result {
		selected[assignment.AssignmentID] = assignment
	}
	desiredState := make(map[string]string, len(desired))
	for _, assignment := range desired {
		if !isCanonicalAssignment(assignment) || assignment.AssignmentID == "" {
			continue
		}
		state := assignment.State
		if state == "" {
			state = "active"
		}
		desiredState[assignment.AssignmentID] = state
	}
	for _, assignment := range previous {
		if assignment.AssignmentID == "" {
			continue
		}
		if next, exists := selected[assignment.AssignmentID]; exists && !replacedWorker(assignment, next) {
			continue
		}
		// An assignment omitted from the complete snapshot, or already marked
		// draining/detached by the server, is no longer an LKG authorization.
		// A staged row is retained: it is the server's pending replacement and
		// must remain available to the next exact readiness attempt alongside
		// the active LKG.
		state, exists := desiredState[assignment.AssignmentID]
		if !exists || state != "active" && state != "staged" {
			continue
		}
		result = append(result, assignment)
	}
	return result
}

// replacedWorkerGrace is how long the worker an update replaced gets new streams next to its successor, from when the edge
// first saw both. The server authorizes its carrier as long (runtimeattachment.previousCarrierGrace).
const replacedWorkerGrace = 30 * time.Second

// admit installs the admissions of the tunnels' connections. One the registry cannot take is reported and costs only its
// own route.
func (w *RouteWorker) admit(ctx context.Context, admissions []datacarrier.DurableAdmission) error {
	err := w.DurableAdmissions.Replace(admissions, time.Now().UTC())
	var refused *datacarrier.AdmissionsLeftOut
	var routes []string
	if errors.As(err, &refused) {
		routes = refused.RouteIDs
	} else if err != nil {
		return err
	}
	w.refused.report(ctx, w.Reporter, "tunnel_admission", "tunnel_connections_left_out", routes, err)
	return nil
}

// pendingAdmissions admits the candidates and the previous assignments still needed next to them; a replaced worker's
// only until its grace ends, however often the candidate is retried.
func (w *RouteWorker) pendingAdmissions(candidate, previous, desired []control.RouteAssignment) ([]datacarrier.DurableAdmission, error) {
	admissions, err := CanonicalDurableAdmissions(canonicalPendingAdmissionAssignments(candidate, previous, desired))
	if err != nil {
		return nil, err
	}
	successor := make(map[string]string, len(candidate))
	for _, assignment := range candidate {
		successor[assignment.AssignmentID] = assignment.ConnectorSessionID
	}
	until := make(map[string]time.Time)
	for i := range admissions {
		admission := &admissions[i]
		if session, ok := successor[admission.AssignmentID]; !ok || session == admission.Identity.SessionID {
			continue
		}
		key := admission.AssignmentID + "\x00" + admission.Identity.SessionID
		if admission.ServesUntil = w.replacedUntil[key]; admission.ServesUntil.IsZero() {
			admission.ServesUntil = time.Now().Add(replacedWorkerGrace)
		}
		until[key] = admission.ServesUntil
	}
	w.replacedUntil = until
	return admissions, nil
}

// replacedWorker reports whether next is previous's assignment moved to a newer worker of the same machine (pb update):
// a tunnel's assignment keeps its id then, and only the carrier's session tells the two apart.
func replacedWorker(previous, next control.RouteAssignment) bool {
	return previous.AccountID == next.AccountID && previous.HostID == next.HostID && previous.TunnelID == next.TunnelID &&
		previous.RouteID == next.RouteID && previous.AssignmentGeneration < next.AssignmentGeneration &&
		previous.MachineIdentityPublicKey == next.MachineIdentityPublicKey &&
		previous.AccessMode == next.AccessMode && previous.ViewerPolicyGeneration == next.ViewerPolicyGeneration &&
		previous.ConnectorSessionID != next.ConnectorSessionID
}

// CanonicalDurableAdmissions builds the carrier admissions of the canonical route assignments.
func CanonicalDurableAdmissions(assignments []control.RouteAssignment) ([]datacarrier.DurableAdmission, error) {
	result := make([]datacarrier.DurableAdmission, 0, len(assignments))
	for _, assignment := range assignments {
		if err := validateCanonicalAssignment(assignment, assignment.NodeID, assignment.EdgeProcessEpoch); err != nil {
			return nil, err
		}
		state := assignment.State
		if state == "" {
			state = "active"
		}
		result = append(result, datacarrier.DurableAdmission{
			Identity: datacarrier.Identity{
				AccountID: assignment.AccountID, HostID: assignment.HostID, TunnelID: assignment.TunnelID,
				ConnectorID: assignment.ConnectorID, SessionID: assignment.ConnectorSessionID,
				ProcessGeneration: assignment.ConnectorProcessGeneration, Generation: assignment.ConfigGeneration,
			},
			EdgeNodeID: assignment.NodeID, EdgeProcessEpoch: assignment.EdgeProcessEpoch,
			AssignmentID: assignment.AssignmentID, RouteID: assignment.RouteID,
			AssignmentGeneration: assignment.AssignmentGeneration, RouteGeneration: assignment.Revision,
			ConfigContentHash: assignment.ConfigContentHash, MachineIdentityPublicKey: assignment.MachineIdentityPublicKey,
			MachineIdentityThumbprint: assignment.MachineIdentityThumbprint, State: state,
		})
	}
	return result, nil
}

func canonicalRouteObservations(assignments []control.RouteAssignment, observedState string) []control.RouteObservation {
	result := make([]control.RouteObservation, 0, len(assignments))
	for _, assignment := range assignments {
		result = append(result, control.RouteObservation{
			RouteID: assignment.RouteID, RouteRevision: int64(assignment.Revision), AssignmentID: assignment.AssignmentID,
			AssignmentGeneration: int64(assignment.AssignmentGeneration), EdgeNodeID: assignment.NodeID,
			EdgeProcessEpoch: assignment.EdgeProcessEpoch,
			ConnectorID:      assignment.ConnectorID, HostID: assignment.HostID, ConnectorGeneration: int64(assignment.Generation),
			ConnectorSessionID: assignment.ConnectorSessionID, ConnectorProcessGeneration: int64(assignment.ConnectorProcessGeneration),
			ConfigGeneration: int64(assignment.ConfigGeneration), ConfigContentHash: assignment.ConfigContentHash,
			AccessMode: assignment.AccessMode, ViewerPolicyGeneration: int64(assignment.ViewerPolicyGeneration),
			State: observedState, ObservedState: observedState,
		})
	}
	return result
}

func detachedCanonicalAssignments(previous, current []control.RouteAssignment) []control.RouteAssignment {
	currentIDs := make(map[string]struct{}, len(current))
	for _, assignment := range current {
		currentIDs[assignment.AssignmentID] = struct{}{}
	}
	result := make([]control.RouteAssignment, 0, len(previous))
	for _, assignment := range previous {
		if _, exists := currentIDs[assignment.AssignmentID]; !exists {
			result = append(result, assignment)
		}
	}
	return result
}

func canonicalSupersededAssignments(desired, selected []control.RouteAssignment) []control.RouteAssignment {
	seen := make(map[string]struct{}, len(selected))
	for _, assignment := range selected {
		seen[assignment.AssignmentID] = struct{}{}
	}
	result := make([]control.RouteAssignment, 0)
	for _, assignment := range desired {
		if !isCanonicalAssignment(assignment) || assignment.State != "" && assignment.State != "active" && assignment.State != "draining" {
			continue
		}
		if _, exists := seen[assignment.AssignmentID]; exists {
			continue
		}
		seen[assignment.AssignmentID] = struct{}{}
		result = append(result, assignment)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].AssignmentID < result[j].AssignmentID })
	return result
}

func mergeCanonicalAssignments(left, right []control.RouteAssignment) []control.RouteAssignment {
	if len(right) == 0 {
		return left
	}
	result := append([]control.RouteAssignment(nil), left...)
	seen := make(map[string]struct{}, len(result)+len(right))
	for _, assignment := range result {
		seen[assignment.AssignmentID] = struct{}{}
	}
	for _, assignment := range right {
		if _, exists := seen[assignment.AssignmentID]; exists {
			continue
		}
		seen[assignment.AssignmentID] = struct{}{}
		result = append(result, assignment)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].AssignmentID < result[j].AssignmentID })
	return result
}

// reportReady reports the served assignments the server does not have as ready: the fresh ones and those its snapshot calls
// otherwise. All of them go after a request that failed, and every fullReportEvery as the net. The server locks each reported
// tunnel and works out its health again, so repeating every one on every tick cost it more than all else 20,000 machines did.
func (w *RouteWorker) reportReady(ctx context.Context, served, fresh []control.RouteAssignment, all bool) error {
	now := time.Now()
	all = all || now.Sub(w.canonicalReportedAt) >= fullReportEvery
	due := served
	if !all {
		due = append([]control.RouteAssignment(nil), fresh...)
		for _, assignment := range served {
			if assignment.ObservedState != "ready" && !slices.ContainsFunc(fresh, func(f control.RouteAssignment) bool { return f.AssignmentID == assignment.AssignmentID }) {
				due = append(due, assignment)
			}
		}
	}
	if err := w.Observer.ObserveRoutes(ctx, w.NodeID, canonicalRouteObservations(due, "ready")); err != nil {
		return err
	}
	w.canonicalPublicationPending = false
	if all {
		w.canonicalReportedAt = now
	}
	return nil
}

// changedCanonicalAssignments are those of current that previous does not hold exactly.
func changedCanonicalAssignments(previous, current []control.RouteAssignment) []control.RouteAssignment {
	held := make(map[string][sha256.Size]byte, len(previous))
	for _, assignment := range previous {
		held[assignment.AssignmentID] = canonicalRouteHash([]control.RouteAssignment{assignment})
	}
	var changed []control.RouteAssignment
	for _, assignment := range current {
		if hash, ok := held[assignment.AssignmentID]; !ok || hash != canonicalRouteHash([]control.RouteAssignment{assignment}) {
			changed = append(changed, assignment)
		}
	}
	return changed
}

func (w *RouteWorker) flushCanonicalDetached(ctx context.Context) error {
	if w == nil || w.canonicalPublicationPending || len(w.canonicalPendingDetached) == 0 {
		return nil
	}
	if err := w.Observer.ObserveRoutes(ctx, w.NodeID, canonicalRouteObservations(w.canonicalPendingDetached, "detached")); err != nil {
		return err
	}
	w.canonicalPendingDetached = nil
	return nil
}

func validateCanonicalAssignment(assignment control.RouteAssignment, nodeID, processEpoch string) error {
	if assignment.AssignmentID == "" || connectorprotocol.ValidateIdentifier(assignment.AssignmentID) != nil ||
		assignment.RouteID == "" || connectorprotocol.ValidateIdentifier(assignment.RouteID) != nil ||
		assignment.AccountID == "" || connectorprotocol.ValidateIdentifier(assignment.AccountID) != nil ||
		assignment.HostID == "" || connectorprotocol.ValidateIdentifier(assignment.HostID) != nil ||
		assignment.MachineIdentityPublicKey == "" || assignment.MachineIdentityThumbprint == "" ||
		assignment.TunnelID == "" || connectorprotocol.ValidateIdentifier(assignment.TunnelID) != nil ||
		assignment.ConnectorID == "" || connectorprotocol.ValidateIdentifier(assignment.ConnectorID) != nil ||
		assignment.ConnectorSessionID == "" || connectorprotocol.ValidateIdentifier(assignment.ConnectorSessionID) != nil ||
		assignment.NodeID != nodeID || assignment.EdgeProcessEpoch != processEpoch ||
		connectorprotocol.ValidateOpaqueEpoch(assignment.EdgeProcessEpoch) != nil ||
		assignment.AssignmentGeneration == 0 || assignment.Revision == 0 || assignment.Generation == 0 ||
		assignment.ViewerPolicyGeneration == 0 ||
		assignment.ConnectorProcessGeneration == 0 || assignment.ConfigGeneration == 0 ||
		assignment.OriginAddress != "" || assignment.TargetHost != "" || assignment.TargetPort != 0 {
		return route.ErrInvalid
	}
	publicKey, err := base64url.Decode(assignment.MachineIdentityPublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return route.ErrInvalid
	}
	thumbprint, err := connectorprotocol.IdentityThumbprint(ed25519.PublicKey(publicKey))
	if err != nil || thumbprint != assignment.MachineIdentityThumbprint {
		return route.ErrInvalid
	}
	if assignment.TargetRouteID != "" && assignment.TargetRouteID != assignment.RouteID {
		return route.ErrInvalid
	}
	if assignment.TargetConnectorSessionID != "" && assignment.TargetConnectorSessionID != assignment.ConnectorSessionID {
		return route.ErrInvalid
	}
	if assignment.TargetConnectorProcessGen != 0 && assignment.TargetConnectorProcessGen != assignment.ConnectorProcessGeneration {
		return route.ErrInvalid
	}
	if assignment.TargetConfigGeneration != 0 && assignment.TargetConfigGeneration != assignment.ConfigGeneration {
		return route.ErrInvalid
	}
	if len(assignment.ConfigContentHash) != len("sha256:")+64 || !strings.HasPrefix(assignment.ConfigContentHash, "sha256:") {
		return route.ErrInvalid
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(assignment.ConfigContentHash, "sha256:")); err != nil {
		return route.ErrInvalid
	}
	if assignment.EdgeFailureDomain == "" {
		return route.ErrInvalid
	}
	if assignment.State != "" && assignment.State != "staged" && assignment.State != "active" && assignment.State != "draining" && assignment.State != "detached" {
		return route.ErrInvalid
	}
	if assignment.State == "draining" || assignment.State == "detached" {
		// Withdrawn rows are drained and acknowledged by identity alone; the
		// serving shape (kind, host, match) no longer matters.
		return nil
	}
	switch assignment.Kind {
	case string(route.TunnelHTTPSWSS):
		if assignment.AccessMode != "public" && assignment.AccessMode != "private" && assignment.AccessMode != "team" || assignment.PublicHost == "" || assignment.MatchType == "" || assignment.Protocol == "" {
			return route.ErrInvalid
		}
		if assignment.MatchType == route.MatchManagedExact {
			managedHost := assignment.MatchHostname
			if managedHost == "" {
				managedHost = assignment.PublicHost
			}
			if !route.ValidTunnelHostname(managedHost) {
				return route.ErrInvalid
			}
		}
		if err := validateDomainBindings(assignment.DomainBindings); err != nil {
			return err
		}
	case string(route.TunnelTCP), string(route.TunnelUDP):
		protocol := strings.TrimPrefix(assignment.Kind, "tunnel_")
		if assignment.AccessMode != "public" || assignment.Protocol != protocol || assignment.PublicHost == "" || assignment.MatchType != route.MatchManagedExact || assignment.PathPrefix != "" || assignment.OriginScheme != protocol || assignment.HostOverride != "" || assignment.PreserveHost || len(assignment.DomainBindings) != 0 {
			return route.ErrInvalid
		}
	case string(route.TunnelTLS):
		if assignment.AccessMode != "public" || assignment.Protocol != "tls" || assignment.PublicHost == "" || assignment.MatchType != route.MatchManagedExact || assignment.PathPrefix != "" || assignment.OriginScheme != "tcp" || assignment.HostOverride != "" || assignment.PreserveHost || assignment.PublicTCPListenerID != "listener_tls_443" || assignment.PublicTCPPort != 443 {
			return route.ErrInvalid
		}
		if !route.ValidTunnelHostname(assignment.PublicHost) {
			return route.ErrInvalid
		}
		if err := validateDomainBindings(assignment.DomainBindings); err != nil {
			return err
		}
		for _, binding := range assignment.DomainBindings {
			if binding.MatchType != route.MatchExact {
				return route.ErrInvalid
			}
		}
	case string(route.TunnelPrivateTCP):
		// Private TCP is an access-only carrier binding. It has no public
		// hostname/path and therefore must never be fed to GenerationRegistry.
		if assignment.AccessMode != "private" || assignment.Protocol != "private_tcp" || assignment.PublicHost != "" || assignment.MatchType != "" || assignment.MatchHostname != "" || assignment.WildcardSuffix != "" || assignment.PathPrefix != "" || assignment.Priority != 0 || assignment.HostOverride != "" || assignment.PreserveHost || len(assignment.DomainBindings) != 0 {
			return route.ErrInvalid
		}
	default:
		return route.ErrInvalid
	}
	if assignment.State != "" && assignment.State != "staged" && assignment.State != "active" && assignment.State != "draining" && assignment.State != "detached" {
		return route.ErrInvalid
	}
	return nil
}

func validateDomainBindings(bindings []control.DomainBinding) error {
	if len(bindings) > 256 {
		return route.ErrInvalid
	}
	identities := make(map[string]struct{}, len(bindings))
	hostnames := make(map[string]struct{}, len(bindings))
	for _, binding := range bindings {
		if connectorprotocol.ValidateIdentifier(binding.ID) != nil || binding.Generation == 0 || binding.Hostname == "" ||
			binding.Hostname != strings.ToLower(binding.Hostname) || strings.HasSuffix(binding.Hostname, ".") ||
			strings.ContainsAny(binding.Hostname, "/:@\r\n\x00") {
			return route.ErrInvalid
		}
		hostname := binding.Hostname
		switch binding.MatchType {
		case route.MatchExact:
			if strings.Contains(hostname, "*") {
				return route.ErrInvalid
			}
		case route.MatchOneLabelWildcard:
			if !strings.HasPrefix(hostname, "*.") || strings.Contains(strings.TrimPrefix(hostname, "*."), "*") {
				return route.ErrInvalid
			}
			hostname = strings.TrimPrefix(hostname, "*.")
		default:
			return route.ErrInvalid
		}
		if net.ParseIP(hostname) != nil || len(hostname) > 253 || strings.HasPrefix(hostname, ".") || strings.Contains(hostname, "..") {
			return route.ErrInvalid
		}
		if _, exists := identities[binding.ID]; exists {
			return route.ErrInvalid
		}
		if _, exists := hostnames[binding.Hostname]; exists {
			return route.ErrInvalid
		}
		identities[binding.ID] = struct{}{}
		hostnames[binding.Hostname] = struct{}{}
	}
	return nil
}

func sortRouteRules(rules []route.RouteRule) {
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].ID != rules[j].ID {
			return rules[i].ID < rules[j].ID
		}
		return rules[i].AssignmentID < rules[j].AssignmentID
	})
}

func canonicalRouteHash(assignments []control.RouteAssignment) [sha256.Size]byte {
	type immutableAssignment struct {
		AssignmentID               string                  `json:"assignment_id"`
		AssignmentGeneration       uint64                  `json:"assignment_generation"`
		RouteID                    string                  `json:"route_id"`
		RouteRevision              uint64                  `json:"route_revision"`
		AccountID                  string                  `json:"account_id"`
		HostID                     string                  `json:"host_id"`
		MachineIdentityPublicKey   string                  `json:"machine_identity_public_key"`
		MachineIdentityThumbprint  string                  `json:"machine_identity_thumbprint"`
		TunnelID                   string                  `json:"tunnel_id"`
		ConnectorID                string                  `json:"connector_id"`
		ConnectorGeneration        uint64                  `json:"connector_generation"`
		ConnectorSessionID         string                  `json:"connector_session_id"`
		ConnectorProcessGeneration uint64                  `json:"connector_process_generation"`
		ConfigGeneration           uint64                  `json:"config_generation"`
		ConfigContentHash          string                  `json:"config_content_hash"`
		EdgeNodeID                 string                  `json:"edge_node_id"`
		EdgeProcessEpoch           string                  `json:"edge_process_epoch"`
		EdgeFailureDomain          string                  `json:"edge_failure_domain"`
		Kind                       string                  `json:"kind"`
		PublicHost                 string                  `json:"public_host"`
		MatchType                  string                  `json:"match_type"`
		MatchHostname              string                  `json:"match_hostname"`
		WildcardSuffix             string                  `json:"wildcard_suffix"`
		PathPrefix                 string                  `json:"path_prefix"`
		Priority                   int                     `json:"priority"`
		Protocol                   string                  `json:"protocol"`
		OriginScheme               string                  `json:"origin_scheme"`
		AccessMode                 string                  `json:"access_mode"`
		ViewerPolicyGeneration     uint64                  `json:"viewer_policy_generation"`
		Temporary                  bool                    `json:"temporary"`
		PreserveHost               bool                    `json:"preserve_host"`
		HostOverride               string                  `json:"host_override"`
		TargetRouteID              string                  `json:"target_route_id"`
		TargetConnectorSessionID   string                  `json:"target_connector_session_id"`
		TargetConnectorProcessGen  uint64                  `json:"target_connector_process_generation"`
		TargetConfigGeneration     uint64                  `json:"target_config_generation"`
		DomainBindings             []control.DomainBinding `json:"domain_bindings"`
	}
	ordered := make([]immutableAssignment, 0, len(assignments))
	for _, assignment := range assignments {
		ordered = append(ordered, immutableAssignment{
			AssignmentID: assignment.AssignmentID, AssignmentGeneration: assignment.AssignmentGeneration,
			RouteID: assignment.RouteID, RouteRevision: assignment.Revision, AccountID: assignment.AccountID,
			HostID: assignment.HostID, TunnelID: assignment.TunnelID, ConnectorID: assignment.ConnectorID,
			MachineIdentityPublicKey: assignment.MachineIdentityPublicKey, MachineIdentityThumbprint: assignment.MachineIdentityThumbprint,
			ConnectorGeneration: assignment.Generation, ConnectorSessionID: assignment.ConnectorSessionID,
			ConnectorProcessGeneration: assignment.ConnectorProcessGeneration, ConfigGeneration: assignment.ConfigGeneration,
			ConfigContentHash: assignment.ConfigContentHash, EdgeNodeID: assignment.NodeID,
			EdgeProcessEpoch: assignment.EdgeProcessEpoch, EdgeFailureDomain: assignment.EdgeFailureDomain,
			Kind: assignment.Kind, PublicHost: assignment.PublicHost, MatchType: assignment.MatchType,
			MatchHostname: assignment.MatchHostname, WildcardSuffix: assignment.WildcardSuffix,
			PathPrefix: assignment.PathPrefix, Priority: assignment.Priority, Protocol: assignment.Protocol,
			OriginScheme: assignment.OriginScheme, PreserveHost: assignment.PreserveHost, HostOverride: assignment.HostOverride,
			AccessMode: assignment.AccessMode, ViewerPolicyGeneration: assignment.ViewerPolicyGeneration, Temporary: assignment.Temporary,
			DomainBindings: canonicalDomainBindings(assignment.DomainBindings),
			TargetRouteID:  assignment.TargetRouteID, TargetConnectorSessionID: assignment.TargetConnectorSessionID,
			TargetConnectorProcessGen: assignment.TargetConnectorProcessGen, TargetConfigGeneration: assignment.TargetConfigGeneration,
		})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].RouteID != ordered[j].RouteID {
			return ordered[i].RouteID < ordered[j].RouteID
		}
		return ordered[i].AssignmentID < ordered[j].AssignmentID
	})
	payload, _ := json.Marshal(ordered)
	return sha256.Sum256(payload)
}

// fenceChangedViewerPolicy removes old HTTP rules before a changed audience
// or viewer-policy generation is probed. Existing StreamLeases are canceled
// and fully released before the old assignment is acknowledged as detached.
// Unaffected routes in the complete local snapshot remain active.
func (w *RouteWorker) fenceChangedViewerPolicy(ctx context.Context, desired, selected, refused []control.RouteAssignment) error {
	if w == nil || len(w.canonicalAssignments) == 0 || len(selected) == 0 {
		return nil
	}
	selectedPolicies := make(map[string]control.RouteAssignment, len(selected))
	for _, assignment := range selected {
		if assignment.Kind != string(route.TunnelHTTPSWSS) {
			continue
		}
		selectedPolicies[canonicalPolicyRouteKey(assignment)] = assignment
	}
	fencedRoutes := make(map[string]struct{})
	for _, previous := range w.canonicalAssignments {
		if previous.Kind != string(route.TunnelHTTPSWSS) {
			continue
		}
		replacement, exists := selectedPolicies[canonicalPolicyRouteKey(previous)]
		if !exists || previous.AccessMode == replacement.AccessMode && previous.ViewerPolicyGeneration == replacement.ViewerPolicyGeneration {
			continue
		}
		fencedRoutes[canonicalPolicyRouteKey(previous)] = struct{}{}
	}
	if len(fencedRoutes) == 0 {
		return nil
	}

	remaining := make([]control.RouteAssignment, 0, len(w.canonicalAssignments))
	detached := make([]control.RouteAssignment, 0)
	for _, assignment := range w.canonicalAssignments {
		if _, fence := fencedRoutes[canonicalPolicyRouteKey(assignment)]; fence {
			detached = append(detached, assignment)
			continue
		}
		remaining = append(remaining, assignment)
	}

	generation := w.canonicalGeneration
	if w.canonicalPendingGeneration > generation {
		generation = w.canonicalPendingGeneration
	}
	if activeGeneration := w.Registry.Generation(); activeGeneration > generation {
		generation = activeGeneration
	}
	generation++
	if generation == 0 {
		return route.ErrInvalid
	}
	rules := append(CanonicalRouteRules(remaining), refusalRules(refused, remaining)...)
	sortRouteRules(rules)
	for index := range rules {
		rules[index].Generation = generation
	}
	if err := w.Registry.StageGeneration(generation, rules); err != nil {
		return err
	}
	if err := w.Registry.MarkGenerationReady(generation); err != nil {
		return err
	}
	admissions, err := w.pendingAdmissions(selected, remaining, desired)
	if err != nil {
		return err
	}
	if err := w.admit(ctx, admissions); err != nil {
		return err
	}
	w.canonicalPendingAdmissions = true
	w.canonicalPendingAdmissionsHash = canonicalRouteHash(selected)
	identities := make([]route.RouteIdentity, 0, len(fencedRoutes))
	seenIdentities := make(map[route.RouteIdentity]struct{}, len(fencedRoutes))
	for _, assignment := range detached {
		identity := route.RouteIdentity{AccountID: assignment.AccountID, TunnelID: assignment.TunnelID, RouteID: assignment.RouteID}
		if _, exists := seenIdentities[identity]; exists {
			continue
		}
		seenIdentities[identity] = struct{}{}
		identities = append(identities, identity)
	}
	activateErr := w.Registry.ActivateGenerationFencedRoutes(ctx, generation, identities)
	if w.Registry.Generation() == generation {
		// Activation atomically removed the old matcher rules even if the caller
		// context expires while canceled streams are releasing. Persist this
		// local state so a retry never restores the old public generation.
		w.canonicalGeneration = generation
		w.canonicalHash = canonicalRouteHash(remaining)
		w.canonicalSet = true
		w.canonicalAssignments = append([]control.RouteAssignment(nil), remaining...)
		w.canonicalPendingGeneration = 0
		w.canonicalPendingDetached = mergeCanonicalAssignments(w.canonicalPendingDetached, detached)
	}
	if activateErr != nil {
		return activateErr
	}
	return w.flushCanonicalDetached(ctx)
}

func canonicalPolicyRouteKey(assignment control.RouteAssignment) string {
	return assignment.AccountID + "\x00" + assignment.TunnelID + "\x00" + assignment.RouteID
}

func canonicalDomainBindings(bindings []control.DomainBinding) []control.DomainBinding {
	result := append([]control.DomainBinding(nil), bindings...)
	sort.Slice(result, func(i, j int) bool {
		if result[i].Hostname != result[j].Hostname {
			return result[i].Hostname < result[j].Hostname
		}
		return result[i].ID < result[j].ID
	})
	return result
}

func (w *RouteWorker) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// edgeRewriteRules are an http route's rules, validated again here: a document that no longer validates is ignored (the
// route is served without rules) rather than failing the snapshot, and other protocols never carry rules.
func edgeRewriteRules(assignment control.RouteAssignment) *tunnelrouterules.Rules {
	if assignment.RewriteRules == nil || assignment.Protocol != "http" {
		return nil
	}
	rules, err := tunnelrouterules.Normalize(*assignment.RewriteRules)
	if err != nil || rules.Empty() {
		return nil
	}
	return &rules
}
