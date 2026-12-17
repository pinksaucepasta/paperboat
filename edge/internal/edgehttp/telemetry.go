package edgehttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
	"io"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"

	"github.com/google/uuid"
)

// ErrInvalidRequestTelemetry identifies an invalid wrapper or callback. The
// telemetry path never returns exporter or sink errors to a live request.
var ErrInvalidRequestTelemetry = errors.New("invalid edge request telemetry")

const (
	requestEventStarted   = "edge_request_started"
	requestEventCompleted = "edge_request_completed"
	requestEventFailed    = "edge_request_failed"
	requestEventCanceled  = "edge_request_canceled"
	requestEventRejected  = "edge_request_rejected"

	originEventConnected = "origin_connected"
	originEventFailed    = "origin_connect_failed"

	requestMessageStarted  = "Edge request forwarding started."
	requestMessageComplete = "Edge request forwarding completed."
	requestMessageFailed   = "Edge request forwarding failed."
	requestMessageCanceled = "Edge request forwarding was canceled."
	requestMessageRejected = "Edge request forwarding was rejected."
	originMessageConnected = "Origin connection established."
	originMessageFailed    = "Origin connection failed."
)

var (
	requestRouteKinds = map[string]struct{}{
		"preview_public_https_wss": {},
		"tunnel_https_wss":         {},
		"tunnel_tcp":               {},
		"tunnel_private_tcp":       {},
	}
)

// RequestInfo is safe routing identity supplied by the owner of a request.
// It is intentionally separate from http.Request so hostnames, URLs, headers,
// and body data never enter telemetry by accident. Values with an unknown
// identifier prefix are discarded before an event is constructed.
type RequestInfo struct {
	IDs           sharedtelemetry.SafeIDs
	Generations   sharedtelemetry.Generations
	CorrelationID string
	RouteKind     string
	Protocol      string
}

// RequestTelemetryConfig wires the producer to the dependency-safe telemetry
// primitives. Metrics and events may independently be nil for composition in
// tests or in a process that only enables one sink.
type RequestTelemetryConfig struct {
	Metrics       *sharedmetrics.Metrics
	Events        *sharedtelemetry.EventLog
	Clock         func() time.Time
	Info          RequestInfo
	IDs           sharedtelemetry.SafeIDs
	Generations   sharedtelemetry.Generations
	CorrelationID string
	RouteKind     string
}

// RequestTelemetry records terminal request/origin outcomes and wraps live
// HTTP forwarding without buffering request or response bodies.
type RequestTelemetry struct {
	metrics *sharedmetrics.Metrics
	events  *sharedtelemetry.EventLog
	clock   func() time.Time
	base    RequestInfo
}

// NewRequestTelemetry constructs a request producer. It never starts a
// goroutine and is safe to share between handlers and transports.
func NewRequestTelemetry(config RequestTelemetryConfig) (*RequestTelemetry, error) {
	if config.Clock == nil {
		config.Clock = time.Now
	}
	base := config.Info
	if base.IDs == (sharedtelemetry.SafeIDs{}) {
		base.IDs = config.IDs
	}
	if base.Generations == (sharedtelemetry.Generations{}) {
		base.Generations = config.Generations
	}
	if base.CorrelationID == "" {
		base.CorrelationID = config.CorrelationID
	}
	if base.RouteKind == "" {
		base.RouteKind = config.RouteKind
	}
	return &RequestTelemetry{metrics: config.Metrics, events: config.Events, clock: config.Clock, base: base}, nil
}

type requestInfoContextKey struct{}

// WithRequestTelemetryInfo associates safe route identity with a request. The
// wrapper copies only this typed value and never serializes the context.
func WithRequestTelemetryInfo(ctx context.Context, info RequestInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestInfoContextKey{}, info)
}

// RequestTelemetryInfo returns the typed request identity, if one was set.
func RequestTelemetryInfo(ctx context.Context) (RequestInfo, bool) {
	if ctx == nil {
		return RequestInfo{}, false
	}
	info, ok := ctx.Value(requestInfoContextKey{}).(RequestInfo)
	return info, ok
}

// Handler wraps an inbound edge handler. It preserves request context,
// streaming writes, trailers, flushing, hijacking, and response interfaces.
func (p *RequestTelemetry) Handler(next http.Handler) http.Handler {
	if next == nil {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if p == nil || request == nil {
			next.ServeHTTP(writer, request)
			return
		}
		request = request.WithContext(withFailureReport(request.Context()))
		info := p.infoFor(request.Context())
		ctx, visit := withVisitorStream(request.Context())
		request = request.WithContext(ctx)
		lifecycle := p.startRequest(request.Context(), info, requestProtocol(request), isWebSocketUpgrade(request.Header))
		lifecycle.visit = visit
		requestContext, supportReference := withRequestSupportReference(request.Context())
		if node := info.IDs.EdgeNodeID; node != "" {
			writer.Header().Set(edgeNodeHeader, node)
		}
		wrappedWriter := &requestResponseWriter{ResponseWriter: writer, lifecycle: lifecycle, supportReference: supportReference}
		wrappedRequest := request.Clone(WithRequestTelemetryInfo(requestContext, lifecycle.info))
		if request.Body != nil {
			wrappedRequest.Body = &requestBody{ReadCloser: request.Body, add: lifecycle.addIngress}
		}
		hijacked := false
		defer func() {
			if value := recover(); value != nil {
				if value != http.ErrAbortHandler {
					lifecycle.finishWith(errRequestHandlerPanic)
				} else if ctxErr(lifecycle.ctx) != context.Canceled {
					// The proxy cut a response it had started and the visitor is still there. The lifecycle's own
					// accounting is unchanged; only the line is written, unless the carrier side already did.
					lifecycle.logFailure(errResponseAborted)
				}
				panic(value)
			}
			if wrappedWriter.hijacked.Load() {
				hijacked = true
			}
			if !hijacked {
				lifecycle.finish()
			}
		}()
		next.ServeHTTP(wrappedWriter, wrappedRequest)
	})
}

// WrapHandler is an explicit alias for Handler for assembly code that uses
// Wrap* names for both HTTP sides.
func (p *RequestTelemetry) WrapHandler(next http.Handler) http.Handler {
	return p.Handler(next)
}

// RoundTripper wraps a forwarding transport. It observes request and response
// bytes as they are read, and closes the response lifecycle on EOF, Close, or
// request-context cancellation.
func (p *RequestTelemetry) RoundTripper(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		//paperboat:allow-source-policy default-http owner=edgehttp reason=explicit-roundtripper-fallback
		next = http.DefaultTransport
	}
	return requestRoundTripper{producer: p, next: next}
}

// WrapRoundTripper is an explicit alias for RoundTripper.
func (p *RequestTelemetry) WrapRoundTripper(next http.RoundTripper) http.RoundTripper {
	return p.RoundTripper(next)
}

type requestRoundTripper struct {
	producer *RequestTelemetry
	next     http.RoundTripper
}

func (t requestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if t.next == nil {
		return nil, ErrInvalidRequestTelemetry
	}
	if request == nil {
		return nil, ErrInvalidRequestTelemetry
	}
	if t.producer == nil {
		return t.next.RoundTrip(request)
	}
	request = request.WithContext(withFailureReport(request.Context()))
	info := t.producer.infoFor(request.Context())
	protocol := requestProtocol(request)
	ctx, visit := withVisitorStream(request.Context())
	request = request.WithContext(ctx)
	lifecycle := t.producer.startRequest(request.Context(), info, protocol, isWebSocketUpgrade(request.Header))
	lifecycle.visit = visit
	info = lifecycle.info
	request = request.WithContext(WithRequestTelemetryInfo(request.Context(), info))
	lifecycle.route = info.RouteKind
	if request.Body != nil && request.Body != http.NoBody {
		request = request.Clone(request.Context())
		request.Body = &requestBody{ReadCloser: request.Body, add: lifecycle.addIngress}
	}
	response, err := t.next.RoundTrip(request)
	if err != nil {
		t.producer.recordOriginFailure(request.Context(), info, protocol, err)
		lifecycle.finishWith(err)
		return nil, err
	}
	originProtocol := responseProtocol(request, response)
	t.producer.recordOriginConnected(info, originProtocol)
	t.producer.recordProtocolUpgrade(request, response, protocol, originProtocol)
	if response == nil {
		lifecycle.finish()
		return nil, nil
	}
	lifecycle.setStatus(response.StatusCode)
	if response.Body == nil {
		response.Body = http.NoBody
	}
	original := response.Body
	response.Body = newResponseBody(request.Context(), original, lifecycle)
	if writer, ok := original.(io.Writer); ok && response.StatusCode == http.StatusSwitchingProtocols {
		// ReverseProxy bridges an upgraded connection only through a writable body.
		response.Body = upgradedResponseBody{ReadCloser: response.Body, Writer: writer}
	}
	return response, nil
}

// upgradedResponseBody keeps the origin's Write on a counted 101 body.
type upgradedResponseBody struct {
	io.ReadCloser
	io.Writer
}

func (p *RequestTelemetry) infoFor(ctx context.Context) RequestInfo {
	info := p.base
	if contextInfo, ok := RequestTelemetryInfo(ctx); ok {
		if contextInfo.IDs != (sharedtelemetry.SafeIDs{}) {
			info.IDs = contextInfo.IDs
		}
		if contextInfo.Generations != (sharedtelemetry.Generations{}) {
			info.Generations = contextInfo.Generations
		}
		if contextInfo.CorrelationID != "" {
			info.CorrelationID = contextInfo.CorrelationID
		}
		if contextInfo.RouteKind != "" {
			info.RouteKind = contextInfo.RouteKind
		}
		if contextInfo.Protocol != "" {
			info.Protocol = contextInfo.Protocol
		}
	}
	info.IDs = safeRequestIDs(info.IDs)
	if _, ok := requestRouteKinds[info.RouteKind]; !ok {
		info.RouteKind = ""
	}
	if !safeRequestCorrelation(info.CorrelationID) {
		info.CorrelationID = ""
	}
	return info
}

func (p *RequestTelemetry) startRequest(ctx context.Context, info RequestInfo, protocol string, upgraded bool) *requestLifecycle {
	if p == nil {
		return &requestLifecycle{ctx: ctx, protocol: protocol, started: time.Now(), upgraded: upgraded}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if protocol == "" {
		protocol = "http"
	}
	if info.CorrelationID == "" {
		info.CorrelationID = "correlation_" + uuid.NewString()
	}
	if info.IDs.RequestID == "" {
		info.IDs.RequestID = "request_" + uuid.NewString()
	}
	started := p.now()
	lifecycle := &requestLifecycle{producer: p, ctx: ctx, info: info, protocol: protocol, started: started, upgraded: upgraded}
	p.emit(started, requestEventStarted, sharedtelemetry.SeverityDebug, sharedtelemetry.OutcomeStateChange, requestMessageStarted, info)
	return lifecycle
}

func (p *RequestTelemetry) now() time.Time {
	at := time.Now()
	if p != nil && p.clock != nil {
		at = p.clock()
	}
	if at.IsZero() {
		at = time.Now()
	}
	return at.UTC()
}

func (p *RequestTelemetry) emit(at time.Time, name string, severity sharedtelemetry.EventSeverity, outcome sharedtelemetry.EventOutcome, message string, info RequestInfo) {
	if p == nil || p.events == nil {
		return
	}
	_, _, _ = p.events.TryRecord(sharedtelemetry.EventInput{
		At: at, Severity: severity, Component: health.DimensionEdge,
		Name: name, Code: name, Outcome: outcome, Message: message,
		CorrelationID: info.CorrelationID, IDs: safeRequestIDs(info.IDs), Generations: info.Generations,
		Retry: health.RetryNone,
	})
}

func (p *RequestTelemetry) emitOrigin(at time.Time, name string, severity sharedtelemetry.EventSeverity, outcome sharedtelemetry.EventOutcome, message string, info RequestInfo) {
	if p == nil || p.events == nil {
		return
	}
	_, _, _ = p.events.TryRecord(sharedtelemetry.EventInput{
		At: at, Severity: severity, Component: health.DimensionOrigin,
		Name: name, Code: name, Outcome: outcome, Message: message,
		CorrelationID: info.CorrelationID, IDs: safeRequestIDs(info.IDs), Generations: info.Generations,
		Retry: health.RetryNone,
	})
}

func (p *RequestTelemetry) recordOriginConnected(info RequestInfo, protocol string) {
	if p == nil {
		return
	}
	protocol = normalizeOriginProtocol(protocol)
	if p.metrics != nil {
		_ = p.metrics.IncCounter(edgetelemetry.MetricOriginConnections, sharedmetrics.Labels{
			"protocol": protocol, "outcome": "success",
		})
	}
	p.emitOrigin(p.now(), originEventConnected, sharedtelemetry.SeverityDebug, sharedtelemetry.OutcomeSuccess, originMessageConnected, info)
}

func (p *RequestTelemetry) recordOriginFailure(ctx context.Context, info RequestInfo, protocol string, err error) {
	if p == nil {
		return
	}
	reason := originFailureReason(err)
	outcome := "failed"
	eventOutcome := sharedtelemetry.OutcomeFailed
	severity := sharedtelemetry.SeverityError
	if requestCanceled(ctx, err) {
		outcome = "canceled"
		eventOutcome = sharedtelemetry.OutcomeCanceled
		severity = sharedtelemetry.SeverityInfo
	} else if reason == "timeout" {
		outcome = "timeout"
	}
	if p.metrics != nil {
		_ = p.metrics.IncCounter(edgetelemetry.MetricOriginConnections, sharedmetrics.Labels{
			"protocol": normalizeOriginProtocol(protocol), "outcome": outcome,
		})
		if outcome != "canceled" {
			_ = p.metrics.IncCounter(edgetelemetry.MetricOriginFailures, sharedmetrics.Labels{
				"protocol": normalizeOriginProtocol(protocol), "reason": reason,
			})
		}
	}
	p.emitOrigin(p.now(), originEventFailed, severity, eventOutcome, originMessageFailed, info)
	if severity == sharedtelemetry.SeverityError && firstFailureOfRequest(ctx) {
		logging.Failure(ctx, 0, err, info.CorrelationID)
	}
}

func (p *RequestTelemetry) recordProtocolUpgrade(request *http.Request, response *http.Response, from, to string) {
	if p == nil || p.metrics == nil {
		return
	}
	if request != nil && isWebSocketUpgrade(request.Header) && response != nil && response.StatusCode == http.StatusSwitchingProtocols {
		from = upgradeFromRequest(request, from)
		if from != "" {
			_ = p.metrics.IncCounter(edgetelemetry.MetricProtocolUpgrades, sharedmetrics.Labels{"from": from, "to": "websocket"})
		}
		return
	}
	from = normalizeUpgradeFrom(from)
	to = normalizeUpgradeTo(to)
	if from == "" || to == "" || from == to {
		return
	}
	_ = p.metrics.IncCounter(edgetelemetry.MetricProtocolUpgrades, sharedmetrics.Labels{"from": from, "to": to})
}

func (p *RequestTelemetry) recordInboundUpgrade(info RequestInfo, request *http.Request) {
	if p == nil || p.metrics == nil || request == nil {
		return
	}
	from := normalizeUpgradeFrom(requestProtocol(request))
	if from == "" {
		from = "http1"
	}
	_ = p.metrics.IncCounter(edgetelemetry.MetricProtocolUpgrades, sharedmetrics.Labels{"from": from, "to": "websocket"})
}

func upgradeFromRequest(request *http.Request, fallback string) string {
	if request != nil {
		if request.ProtoMajor >= 2 {
			return "http2"
		}
		return "http1"
	}
	if fallback == "websocket" {
		return "http1"
	}
	return normalizeUpgradeFrom(fallback)
}

func (p *RequestTelemetry) incrementBytes(direction string, count uint64) {
	if p == nil || count == 0 {
		return
	}
	edgetelemetry.RecordTraffic(direction, count)
	if p.metrics == nil {
		return
	}
	_ = p.metrics.AddCounter(edgetelemetry.MetricTrafficBytes, sharedmetrics.Labels{"direction": direction}, count)
}

type requestLifecycle struct {
	producer *RequestTelemetry
	ctx      context.Context
	info     RequestInfo
	protocol string
	route    string
	started  time.Time
	upgraded bool
	status   atomic.Int32
	once     sync.Once

	// For the failure line only: see logFailure.
	visit             *visitorStream
	bytesIn, bytesOut atomic.Uint64
	edgeError         atomic.Pointer[string]
}

func (l *requestLifecycle) addIngress(count int) {
	if count > 0 && l != nil && l.producer != nil {
		l.bytesIn.Add(uint64(count))
		l.producer.incrementBytes("ingress", uint64(count))
	}
}

func (l *requestLifecycle) addEgress(count int) {
	if count > 0 && l != nil && l.producer != nil {
		l.bytesOut.Add(uint64(count))
		l.producer.incrementBytes("egress", uint64(count))
	}
}

func (l *requestLifecycle) setStatus(status int) {
	if l != nil && status > 0 {
		l.status.Store(int32(status))
	}
}

// noteVisitorError counts a refusal or failure the visitor received, by its X-Paperboat-Error code.
func (l *requestLifecycle) noteVisitorError(status int, code string) {
	if l == nil || l.producer == nil || l.producer.metrics == nil {
		return
	}
	if labels, ok := edgetelemetry.VisitorErrorLabels(status, code); ok {
		_ = l.producer.metrics.IncCounter(edgetelemetry.MetricVisitorErrors, labels)
	}
}

func (l *requestLifecycle) finish() { l.finishWith(nil) }

func (l *requestLifecycle) finishWith(cause error) {
	if l == nil {
		return
	}
	l.once.Do(func() {
		outcome := sharedtelemetry.OutcomeSuccess
		name := requestEventCompleted
		severity := sharedtelemetry.SeverityDebug
		message := requestMessageComplete
		var failure error
		if requestCanceled(l.ctx, cause) {
			outcome = sharedtelemetry.OutcomeCanceled
			name = requestEventCanceled
			severity = sharedtelemetry.SeverityInfo
			message = requestMessageCanceled
		} else if errors.Is(ctxErr(l.ctx), context.DeadlineExceeded) || requestCauseMatches(cause, func(err error) bool { return err == context.DeadlineExceeded }) || cause != nil && !requestErrorLeaves(cause, func(err error) bool { return err == io.EOF }, true) {
			outcome = sharedtelemetry.OutcomeFailed
			name = requestEventFailed
			severity = sharedtelemetry.SeverityError
			message = requestMessageFailed
			if failure = cause; failure == nil {
				failure = context.DeadlineExceeded
			}
		} else if status := int(l.status.Load()); status >= http.StatusBadRequest && status < http.StatusInternalServerError {
			outcome = sharedtelemetry.OutcomeRejected
			name = requestEventRejected
			severity = sharedtelemetry.SeverityWarn
			message = requestMessageRejected
		} else if status := int(l.status.Load()); status >= http.StatusInternalServerError {
			outcome = sharedtelemetry.OutcomeFailed
			name = requestEventFailed
			severity = sharedtelemetry.SeverityError
			message = requestMessageFailed
			failure = failedStatus(status)
		}
		if l.producer != nil {
			if l.producer.metrics != nil {
				if l.route != "" {
					_ = l.producer.metrics.IncCounter(edgetelemetry.MetricRouteRequests, sharedmetrics.Labels{
						"route_kind": l.route, "outcome": string(outcome),
					})
					_ = l.producer.metrics.ObserveHistogram(edgetelemetry.MetricStreamDuration, sharedmetrics.Labels{"route_kind": l.info.RouteKind}, l.durationSeconds())
				} else {
					_ = l.producer.metrics.IncCounter(edgetelemetry.MetricEdgeRequests, sharedmetrics.Labels{
						"protocol": normalizeEdgeProtocol(l.protocol), "outcome": string(outcome),
					})
				}
				if outcome == sharedtelemetry.OutcomeCanceled {
					_ = l.producer.metrics.IncCounter(edgetelemetry.MetricStreamCancellations, sharedmetrics.Labels{"reason": cancellationReason(l.ctx, cause)})
				}
			}
			l.producer.emit(l.producer.now(), name, severity, outcome, message, l.info)
			if severity == sharedtelemetry.SeverityError {
				l.reportFailure(failure)
			}
		}
		if outcome == sharedtelemetry.OutcomeFailed {
			l.logFailure(cause)
		}
	})
}

// failedStatus is a request that failed with nothing but its 5xx response status.
type failedStatus int

func (s failedStatus) Error() string         { return "request failed with status " + strconv.Itoa(int(s)) }
func (s failedStatus) DiagnosticStatus() int { return int(s) }

// reportFailure sends a failed request as an error event. The two calls are two source lines, so each kind has its own
// event group and limit: an application answering 500 cannot use up the limit of the edge's own forwarding failures.
func (l *requestLifecycle) reportFailure(failure error) {
	if !firstFailureOfRequest(l.ctx) {
		return
	}
	if status, ok := failure.(failedStatus); ok {
		logging.Failure(l.ctx, 0, status, l.info.CorrelationID) // a 5xx answer
		return
	}
	logging.Failure(l.ctx, 0, failure, l.info.CorrelationID) // the edge's own forwarding failure
}

type failureReportedKey struct{}

// withFailureReport gives one inbound request a place to record that its failure was reported, shared by the request
// and the origin round trips made for it.
func withFailureReport(ctx context.Context) context.Context {
	if ctx.Value(failureReportedKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, failureReportedKey{}, new(atomic.Bool))
}

// firstFailureOfRequest reports whether no failure of this request was reported yet, and marks one as reported: one
// failed forward is seen by the origin round trip and again by the request around it, and is one event.
func firstFailureOfRequest(ctx context.Context) bool {
	if ctx == nil {
		return true
	}
	reported, ok := ctx.Value(failureReportedKey{}).(*atomic.Bool)
	return !ok || reported.CompareAndSwap(false, true)
}

func (l *requestLifecycle) durationSeconds() float64 {
	duration := time.Since(l.started)
	if l.producer != nil {
		at := l.producer.now()
		if at.After(l.started) {
			duration = at.Sub(l.started)
		}
	}
	if duration < 0 {
		return 0
	}
	return duration.Seconds()
}

type requestBody struct {
	io.ReadCloser
	add func(int)
}

func (b *requestBody) Read(payload []byte) (int, error) {
	if b == nil || b.ReadCloser == nil {
		return 0, io.EOF
	}
	n, err := b.ReadCloser.Read(payload)
	if n > 0 && b.add != nil {
		b.add(n)
	}
	return n, err
}

type responseBody struct {
	body      io.ReadCloser
	lifecycle *requestLifecycle
	stopMu    sync.Mutex
	stop      func() bool
	once      sync.Once
	err       error
	// closing is set before the edge closes the body itself: a read blocked on it then fails with the edge's own
	// teardown (a local stream reset), which ends the request and is not its failure.
	closing atomic.Bool
}

func newResponseBody(ctx context.Context, body io.ReadCloser, lifecycle *requestLifecycle) io.ReadCloser {
	wrapped := &responseBody{body: body, lifecycle: lifecycle}
	if ctx == nil {
		ctx = context.Background()
	}
	wrapped.stopMu.Lock()
	wrapped.stop = context.AfterFunc(ctx, func() {
		if wrapped.lifecycle != nil {
			wrapped.lifecycle.finishWith(ctx.Err())
		}
		_ = wrapped.Close()
	})
	wrapped.stopMu.Unlock()
	return wrapped
}

func (b *responseBody) Read(payload []byte) (int, error) {
	if b == nil || b.body == nil {
		return 0, io.EOF
	}
	n, err := b.body.Read(payload)
	if b.lifecycle != nil {
		b.lifecycle.addEgress(n)
	}
	if err != nil {
		b.finish(err)
	}
	return n, err
}

func (b *responseBody) WriteTo(writer io.Writer) (int64, error) {
	if b == nil || b.body == nil {
		return 0, io.EOF
	}
	counting := responseCountingWriter{Writer: writer, lifecycle: b.lifecycle}
	var n int64
	var err error
	if source, ok := b.body.(io.WriterTo); ok {
		n, err = source.WriteTo(&counting)
	} else {
		n, err = io.Copy(&counting, b.body)
	}
	if err != nil {
		b.finish(err)
	} else {
		b.finish(nil)
	}
	return n, err
}

func (b *responseBody) Close() error {
	if b == nil {
		return nil
	}
	b.closing.Store(true)
	b.once.Do(func() {
		b.stopMu.Lock()
		stop := b.stop
		b.stopMu.Unlock()
		if stop != nil {
			stop()
		}
		if b.body != nil {
			b.err = b.body.Close()
		}
		b.end(b.err) // the close's own error still counts
	})
	return b.err
}

// finish ends the request with a read's error; one after the edge's own Close is that close's doing.
func (b *responseBody) finish(err error) {
	if b != nil && b.closing.Load() {
		err = nil
	}
	b.end(err)
}

func (b *responseBody) end(err error) {
	if b == nil || b.lifecycle == nil {
		return
	}
	if requestErrorLeaves(err, func(leaf error) bool { return leaf == io.EOF }, true) {
		err = nil
	}
	b.lifecycle.finishWith(err)
}

type responseCountingWriter struct {
	io.Writer
	lifecycle *requestLifecycle
}

func (w *responseCountingWriter) Write(payload []byte) (int, error) {
	if w == nil || w.Writer == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := w.Writer.Write(payload)
	if w.lifecycle != nil {
		w.lifecycle.addEgress(n)
	}
	return n, err
}

type requestResponseWriter struct {
	http.ResponseWriter
	lifecycle *requestLifecycle
	hijacked  atomic.Bool
	wroteHead atomic.Bool
	// supportReference is this request's one support reference.
	supportReference string
}

func (w *requestResponseWriter) paperboatSupportReference() string {
	if w == nil {
		return ""
	}
	return w.supportReference
}

func (w *requestResponseWriter) Header() http.Header {
	return w.ResponseWriter.Header()
}

func (w *requestResponseWriter) WriteHeader(status int) {
	if w == nil || w.ResponseWriter == nil {
		return
	}
	if w.wroteHead.CompareAndSwap(false, true) {
		if w.lifecycle != nil {
			w.lifecycle.setStatus(status)
			w.lifecycle.noteVisitorError(status, w.ResponseWriter.Header().Get("X-Paperboat-Error"))
			// The edge names why it answered with its own error page; keep that code for the failure line.
			if code := w.ResponseWriter.Header().Get("X-Paperboat-Error"); status >= http.StatusInternalServerError && edgeErrorCode(code) {
				w.lifecycle.edgeError.Store(&code)
			}
		}
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *requestResponseWriter) Write(payload []byte) (int, error) {
	if w == nil || w.ResponseWriter == nil {
		return 0, io.ErrClosedPipe
	}
	if !w.wroteHead.Load() {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(payload)
	if w.lifecycle != nil {
		w.lifecycle.addEgress(n)
		if err != nil {
			w.lifecycle.finishWith(err)
		}
	}
	return n, err
}

func (w *requestResponseWriter) Flush() {
	_ = w.FlushError()
}

func (w *requestResponseWriter) FlushError() error {
	if !w.wroteHead.Load() {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(interface{ FlushError() error }); ok {
		return flusher.FlushError()
	}
	flusher, ok := w.ResponseWriter.(http.Flusher)
	if !ok {
		return http.ErrNotSupported
	}
	flusher.Flush()
	return nil
}

func (w *requestResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	connection, buffered, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.hijacked.Store(true)
	if w.lifecycle != nil {
		w.lifecycle.setStatus(http.StatusSwitchingProtocols)
		if w.lifecycle.producer != nil && w.lifecycle.upgraded {
			w.lifecycle.producer.recordInboundUpgrade(w.lifecycle.info, nil)
		}
	}
	return &trackedConn{Conn: connection, lifecycle: w.lifecycle}, buffered, nil
}

func (w *requestResponseWriter) Push(target string, options *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, options)
}

func (w *requestResponseWriter) ReadFrom(source io.Reader) (int64, error) {
	if !w.wroteHead.Load() {
		w.WriteHeader(http.StatusOK)
	}
	if readerFrom, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		counting := requestCountingReader{Reader: source, lifecycle: w.lifecycle}
		n, err := readerFrom.ReadFrom(&counting)
		if err != nil && w.lifecycle != nil {
			w.lifecycle.finishWith(err)
		}
		return n, err
	}
	return io.Copy(w, source)
}

func (w *requestResponseWriter) EnableFullDuplex() error {
	if duplex, ok := w.ResponseWriter.(interface{ EnableFullDuplex() error }); ok {
		return duplex.EnableFullDuplex()
	}
	return nil
}

func (w *requestResponseWriter) Unwrap() http.ResponseWriter {
	if w == nil {
		return nil
	}
	return w.ResponseWriter
}

type requestCountingReader struct {
	io.Reader
	lifecycle *requestLifecycle
}

func (r *requestCountingReader) Read(payload []byte) (int, error) {
	n, err := r.Reader.Read(payload)
	if r.lifecycle != nil {
		r.lifecycle.addEgress(n)
	}
	return n, err
}

type trackedConn struct {
	net.Conn
	lifecycle *requestLifecycle
	once      sync.Once
	closeErr  error
	// closing is set before the edge closes the hijacked connection itself (the WebSocket bridge or the upgrade proxy
	// ended): the read still blocked on it fails with "use of closed network connection", which is the edge's own
	// teardown racing Close, not the request's failure (12-17 GO-80).
	closing atomic.Bool
}

func (c *trackedConn) Read(payload []byte) (int, error) {
	n, err := c.Conn.Read(payload)
	if c.lifecycle != nil {
		c.lifecycle.addIngress(n)
		if err != nil && !c.closing.Load() {
			c.lifecycle.finishWith(err)
		}
	}
	return n, err
}

func (c *trackedConn) Write(payload []byte) (int, error) {
	n, err := c.Conn.Write(payload)
	if c.lifecycle != nil {
		c.lifecycle.addEgress(n)
		if err != nil && !c.closing.Load() {
			c.lifecycle.finishWith(err)
		}
	}
	return n, err
}

func (c *trackedConn) Close() error {
	if c == nil || c.Conn == nil {
		return nil
	}
	c.closing.Store(true)
	c.once.Do(func() {
		c.closeErr = c.Conn.Close()
		if c.lifecycle != nil {
			c.lifecycle.finishWith(c.closeErr)
		}
	})
	return c.closeErr
}

func requestProtocol(request *http.Request) string {
	if request == nil {
		return "http"
	}
	if isWebSocketUpgrade(request.Header) {
		return "websocket"
	}
	if request.TLS != nil {
		return "https"
	}
	return "http"
}

func responseProtocol(request *http.Request, response *http.Response) string {
	if request != nil && isWebSocketUpgrade(request.Header) && response != nil && response.StatusCode == http.StatusSwitchingProtocols {
		return "websocket"
	}
	if response != nil && response.ProtoMajor >= 2 {
		if request != nil && request.URL != nil && strings.EqualFold(request.URL.Scheme, "http") {
			return "h2c"
		}
		return "http2"
	}
	return "http1"
}

func normalizeEdgeProtocol(protocol string) string {
	switch protocol {
	case "http", "https", "tcp", "websocket":
		return protocol
	default:
		return "http"
	}
}

func normalizeOriginProtocol(protocol string) string {
	switch protocol {
	case "http1", "http2", "h2c", "tcp", "websocket":
		return protocol
	default:
		return "http1"
	}
}

func normalizeUpgradeFrom(protocol string) string {
	switch protocol {
	case "http1", "http2", "h2c", "tcp":
		return protocol
	case "http", "https":
		return "http1"
	default:
		return ""
	}
}

func normalizeUpgradeTo(protocol string) string {
	switch protocol {
	case "http2", "h2c", "websocket", "tcp":
		return protocol
	default:
		return ""
	}
}

func originFailureReason(err error) string {
	if requestCauseMatches(err, func(leaf error) bool {
		timeout, ok := leaf.(net.Error)
		return leaf == context.DeadlineExceeded || ok && timeout.Timeout()
	}) {
		return "timeout"
	}
	if requestCauseMatches(err, func(leaf error) bool { return leaf == syscall.ECONNREFUSED }) {
		return "refused"
	}
	if requestCauseMatches(err, func(leaf error) bool {
		if _, ok := leaf.(*tls.CertificateVerificationError); ok {
			return true
		}
		operation, ok := leaf.(*net.OpError)
		return ok && operation.Op == "crypto/tls"
	}) {
		return "tls"
	}
	if requestCauseMatches(err, func(leaf error) bool {
		return leaf == syscall.ECONNRESET || leaf == net.ErrClosed || leaf == io.ErrUnexpectedEOF
	}) {
		return "reset"
	}
	if err == nil {
		return "unknown"
	}
	return "unavailable"
}

var errRequestHandlerPanic = errors.New("edge request handler panicked")

// Request callbacks may return joined or malformed error chains. Keep the
// cancellation proof bounded; an unresolved leaf is an operational failure.
func requestErrorLeaves(err error, accept func(error) bool, all bool) bool {
	pending := []error{err}
	found := false
	for remaining := 16; remaining > 0 && len(pending) > 0; remaining-- {
		current := pending[0]
		pending = pending[1:]
		if current == nil {
			if all {
				return false
			}
			continue
		}
		value := reflect.ValueOf(current)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			if all {
				return false
			}
			continue
		}
		if !all && accept(current) {
			return true
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 {
				if all && !accept(current) {
					return false
				}
				found = true
				continue
			}
			capacity := remaining - 1 - len(pending)
			if capacity < 0 {
				capacity = 0
			}
			if len(children) > capacity {
				return false
			}
			pending = append(children, pending...)
		case interface{ Unwrap() error }:
			child := wrapped.Unwrap()
			if child != nil {
				pending = append([]error{child}, pending...)
				continue
			}
			if all && !accept(current) {
				return false
			}
			found = true
		default:
			if all && !accept(current) {
				return false
			}
			found = true
		}
	}
	return all && found && len(pending) == 0
}

func requestCauseMatches(err error, accept func(error) bool) bool {
	return requestErrorLeaves(err, accept, false)
}
func requestCanceled(ctx context.Context, cause error) bool {
	if ctxErr(ctx) == context.DeadlineExceeded {
		return false
	}
	if cause == nil {
		return ctxErr(ctx) == context.Canceled
	}
	return requestErrorLeaves(cause, func(err error) bool {
		if err == context.Canceled {
			return true
		}
		return ctxErr(ctx) == context.Canceled && (err == net.ErrClosed || err == io.ErrClosedPipe || err == io.EOF)
	}, true)
}

func cancellationReason(ctx context.Context, cause error) string {
	switch {
	case errors.Is(ctxErr(ctx), context.DeadlineExceeded):
		return "timeout"
	case errors.Is(ctxErr(ctx), context.Canceled):
		return "client"
	case errors.Is(cause, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(cause, context.Canceled):
		return "client"
	default:
		return "unknown"
	}
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func safeRequestCorrelation(value string) bool {
	return safe.OpaqueID(value)
}

func safeRequestIDs(ids sharedtelemetry.SafeIDs) sharedtelemetry.SafeIDs {
	ids.AccountID = safeRequestID(ids.AccountID)
	ids.ActorID = safeRequestID(ids.ActorID)
	ids.TunnelID = safeRequestID(ids.TunnelID)
	ids.RouteID = safeRequestID(ids.RouteID)
	ids.ConnectorID = safeRequestID(ids.ConnectorID)
	ids.DomainID = safeRequestID(ids.DomainID)
	ids.CertificateID = safeRequestID(ids.CertificateID)
	ids.AssignmentID = safeRequestID(ids.AssignmentID)
	ids.HostID = safeRequestID(ids.HostID)
	ids.MachineID = safeRequestID(ids.MachineID)
	ids.SessionID = safeRequestID(ids.SessionID)
	ids.OperationID = safeRequestID(ids.OperationID)
	ids.RequestID = safeRequestID(ids.RequestID)
	ids.EdgeNodeID = safeRequestID(ids.EdgeNodeID)
	return ids
}

func safeRequestID(value string) string {
	if safe.OpaqueID(value) {
		return value
	}
	return ""
}

func requestIDFor(request *http.Request) string {
	if request != nil {
		if info, ok := RequestTelemetryInfo(request.Context()); ok && safe.OpaqueID(info.IDs.RequestID) {
			return info.IDs.RequestID
		}
	}
	return "request_" + uuid.NewString()
}
