package errorreport

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type signalLimit struct {
	minute  reporting.MinuteCounter
	dropped uint64
}

var process atomic.Pointer[Reporter]

// Install binds the process-owned exporter. The caller owns Flush and restoration.
func Install(r *Reporter) func() {
	old := process.Swap(r)
	return func() { process.CompareAndSwap(r, old) }
}
func Current() *Reporter { return process.Load() }
func safeComponent(s string) bool {
	return s == "paperboat-cli" || s == "paperboat-daemon" || s == "pb" || s == "paperboatd" || s == "paperboat-mobile"
}
func Component(s string) string {
	if s == "paperboatd" || s == "paperboat-daemon" {
		return "paperboat-daemon"
	}
	if s == "paperboat-mobile" {
		return s
	}
	return "paperboat-cli"
}
func Operation(s string) string {
	switch s {
	case "bandwidth", "relay_latency", "peer_stream", "peer_probe", "machine_pairing", "tunnel_observation", "private_authorization", "tunnel_attachment", "runtime_observation", "authorization_keys", "browser_authorization", "revocation_refresh", "peer_network", "recording", "accessor_discovery", "helper_enrollment", "config_sync", "identity_renewal", "machine_control", "peer_identity", "environment_enrollment", "tunnel_enrollment", "connector_admission", "tunnel_bootstrap", "inspector_authorization", "component_start", "component_shutdown", "component_rollback", "route_transition", "exec", "sftp", "rsync", "environments", "team", "desktop", "ping", "relay", "auth", "inbox", "session", "sessions", "machine", "pair", "setup", "uninstall", "install", "send", "share", "transfer", "wait", "bugreport", "resolve", "tag", "approve", "service", "edge", "route", "origin", "dns", "certificate", "access", "login", "logout", "project", "workspace", "connect", "terminal", "ssh", "scp", "serve", "tunnel", "env", "vault", "config", "sync", "update", "doctor", "status", "version", "help", "daemon", "control_request", "runtime_lifecycle", "diagnostic", "whois":
		return s
	}
	if strings.HasPrefix(s, "__runtime-") || s == "__host" || s == "__sessions" || s == "__userdir" {
		return "daemon"
	}
	return "command"
}
func Outcome(s string) string {
	switch s {
	case "success", "failed", "rejected", "canceled", "state_change":
		return s
	case "ok", "ready", "recovered":
		return "success"
	case "failure", "error", "timeout", "unavailable":
		return "failed"
	}
	return "state_change"
}
func (r *Reporter) admitSignal(signal int) bool {
	return r.admitSignalItems(signal, 1)
}

func (r *Reporter) admitSignalItems(signal int, items uint64) bool {
	// Callers hold the submission gate. Already admitted work must complete
	// even when shutdown has closed admission to subsequent producers.
	if r == nil || r.client == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	l := &r.limits[signal]
	limits := [3]uint64{120, detailMetricLimit, 120}
	if !l.minute.Take(time.Now(), limits[signal], items) {
		l.dropped += items
		return false
	}
	return true
}

// Dropped returns locally rejected log, metric item and trace counts.
func (r *Reporter) Dropped() [3]uint64 {
	if r == nil {
		return [3]uint64{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return [3]uint64{r.limits[0].dropped, r.limits[1].dropped, r.limits[2].dropped}
}
func (r *Reporter) context(ctx context.Context) context.Context {
	if supportref.FromContext(ctx) == "" {
		if ref := r.ambientReference.Load(); ref != nil {
			ctx = supportref.WithContext(ctx, *ref)
		}
	}
	return sentry.SetHubOnContext(ctx, sentry.NewHub(r.client, sentry.NewScope()))
}
func (r *Reporter) Observe(ctx context.Context, component, operation, outcome string, duration time.Duration) {
	r.observe(ctx, component, operation, outcome, duration, true)
}

// observe always counts the operation; sendLog false drops only its log (a sampled-out routine success).
func (r *Reporter) observe(ctx context.Context, component, operation, outcome string, duration time.Duration, sendLog bool) {
	if !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	component = Component(component)
	operation = Operation(operation)
	outcome = Outcome(outcome)
	ctx = r.context(ctx)
	attrs := []attribute.Builder{attribute.String("component", component), attribute.String("operation", operation), attribute.String("outcome", outcome)}
	if r.logs && sendLog && r.admitSignal(0) {
		a := append([]attribute.Builder{}, attrs...)
		code := operationCode(outcome)
		if lifecycle, ok := ctx.Value(lifecycleCodeKey{}).(string); ok {
			code = lifecycleCode(lifecycle)
		}
		a = append(a, attribute.String("code", code))
		if component, ok := ctx.Value(lifecycleComponentKey{}).(string); ok {
			a = append(a, attribute.String("service_component", component))
		}
		if dimension, ok := ctx.Value(lifecycleDimensionKey{}).(string); ok {
			a = append(a, attribute.String("dimension", dimension))
		}
		if ref := supportref.FromContext(ctx); ref != "" {
			a = append(a, attribute.String("support_reference", ref))
		}
		logger := sentry.NewLogger(ctx)
		logger.SetAttributes(a...)
		if outcome == "failed" {
			logger.Error().Emit("paperboat.operation")
		} else {
			logger.Info().Emit("paperboat.operation")
		}
	}
	metricItems := uint64(1)
	if duration >= 0 {
		metricItems++
	}
	if r.metrics && r.admitSignalItems(1, metricItems) {
		m := sentry.NewMeter(ctx)
		m.SetAttributes(attrs...)
		m.Count("paperboat.operation.count", 1)
		if duration >= 0 {
			m.Distribution("paperboat.operation.duration", duration.Seconds(), sentry.WithUnit(sentry.UnitSecond))
		}
	}
}
func (r *Reporter) Start(ctx context.Context, component, operation string) (context.Context, func(string)) {
	return r.start(ctx, component, operation, false)
}

// start with routine true is for polls and other transport requests: their successful logs and traces are sampled
// (see DefaultSuccessSampleEvery). The span is started sampled and dropped at end, because the outcome is only known then.
func (r *Reporter) start(ctx context.Context, component, operation string, routine bool) (context.Context, func(string)) {
	if r != nil {
		processComponent := Component(component)
		r.component.CompareAndSwap(nil, &processComponent)
		if ref := supportref.FromContext(ctx); ref != "" {
			r.ambientReference.CompareAndSwap(nil, &ref)
		}
	}
	if !r.beginSubmit(false) {
		return ctx, func(string) {}
	}
	defer r.fence.End()
	operation = Operation(operation)
	component = Component(component)
	r.component.CompareAndSwap(nil, &component)
	if ref := supportref.FromContext(ctx); ref != "" {
		r.ambientReference.CompareAndSwap(nil, &ref)
	}
	started := time.Now()
	ctx = r.context(ctx)
	var span *sentry.Span
	// A bug report recording (recording.go) traces everything, within the same per-minute span limit as any rate.
	recording := activeRecording()
	if (r.rate > 0 || recording != "") && operation != "daemon" && r.admitSignal(2) {
		var sampled []sentry.SpanOption
		if routine || recording != "" {
			sampled = []sentry.SpanOption{sentry.WithSpanSampled(sentry.SampledTrue)}
		}
		if sentry.SpanFromContext(ctx) != nil {
			span = sentry.StartSpan(ctx, "paperboat.operation", append(sampled, sentry.WithDescription(operation))...)
		} else {
			span = sentry.StartTransaction(ctx, operation, append(sampled, sentry.WithOpName("paperboat.operation"))...)
		}
		span.SetTag("component", component)
		span.SetTag("operation", operation)
		if recording != "" {
			span.SetTag("bugreport_reference", recording)
		}
		if ref := supportref.FromContext(ctx); ref != "" {
			span.SetTag("support_reference", ref)
		}
		ctx = span.Context()
	}
	var done atomic.Bool
	return ctx, func(outcome string) {
		if done.Swap(true) {
			return
		}
		outcome = Outcome(outcome)
		keep := !routine || r.sampling.keep(component+"/"+operation, outcome)
		alreadyObserved, _ := ctx.Value(attemptFaultKey{}).(*attemptFault)
		if alreadyObserved == nil || !alreadyObserved.observed.Load() {
			r.observe(ctx, component, operation, outcome, time.Since(started), keep)
		}
		if span != nil {
			if !r.beginSubmit(false) {
				return
			}
			defer r.fence.End()
			if !keep && recording == "" {
				span.Sampled = sentry.SampledFalse
			}
			span.SetTag("outcome", outcome)
			if outcome == "failed" {
				span.Status = sentry.SpanStatusInternalError
			} else if outcome == "canceled" {
				span.Status = sentry.SpanStatusCanceled
			} else if outcome == "rejected" {
				span.Status = sentry.SpanStatusPermissionDenied
			} else {
				span.Status = sentry.SpanStatusOK
			}
			span.Finish()
		}
	}
}

// Transport instruments only requests to this client's configured control origin.
// Redirects and upload URLs never inherit the trace header to another origin.
func Transport(base http.RoundTripper, origin string) http.RoundTripper {
	return TransportOperation(base, origin, "control_request")
}
func TransportOperation(base http.RoundTripper, origin, operation string) http.RoundTripper {
	if base == nil {
		// A caller with no transport (pb one-shots building a machine-control source) gets Paperboat's own, never
		// Go's bare default: rehearsal 2026-11-30 saw their renewals as "Go-http-client/2.0".
		base = defaultPaperboatTransport()
	}
	u, err := url.Parse(origin)
	if err != nil {
		return base
	}
	return ownedTransport{base: base, scheme: u.Scheme, host: u.Host, operation: Operation(operation)}
}

// ReferenceTransport names the support reference on requests to origin and nothing else, for clients whose callers
// observe and report their own failures (the daemons' control loops): the reference is ctx's, else the process's, the
// same one a later report of the failure resolves to, so the server records it under the reference the caller reports.
func ReferenceTransport(base http.RoundTripper, origin string) http.RoundTripper {
	u, err := url.Parse(origin)
	if err != nil || base == nil {
		return base
	}
	return referenceTransport{base: base, scheme: u.Scheme, host: u.Host}
}

type referenceTransport struct {
	base         http.RoundTripper
	scheme, host string
}

func (t referenceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != t.scheme || req.URL.Host != t.host || supportref.Valid(req.Header.Get(supportref.Header)) {
		return t.base.RoundTrip(req)
	}
	reference := supportref.FromContext(Current().ambient(req.Context()))
	if reference == "" {
		return t.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.Header.Set(supportref.Header, reference)
	return t.base.RoundTrip(clone)
}

type ownedTransport struct {
	base         http.RoundTripper
	scheme, host string
	operation    string
}

// lastOwned is the most recent Paperboat server this process talked to; serverclock asks it for the time again
// when the local clock was stepped.
var lastOwned atomic.Pointer[ownedTransport]

func init() { serverclock.SetRemeasure(remeasureServerClock) }

func remeasureServerClock() {
	t := lastOwned.Load()
	if t == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, t.scheme+"://"+t.host+"/v1/server-version", nil)
	if err != nil {
		return
	}
	sent := time.Now()
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return
	}
	_ = response.Body.Close()
	serverclock.Observe(response.Header.Get("Date"), sent, time.Now())
}

func (t ownedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := Current()
	owned := req.URL.Scheme == t.scheme && req.URL.Host == t.host
	clone := req.Clone(req.Context())
	clone.Header.Del("sentry-trace")
	clone.Header.Del("baggage")
	if !owned {
		clone.Header.Del(supportref.Header)
		return t.base.RoundTrip(clone)
	}
	lastOwned.Store(&t)
	if agent := clone.Header.Get("User-Agent"); agent == "" || strings.HasPrefix(agent, "Go-http-client") {
		clone.Header.Set("User-Agent", UserAgent())
	}
	reference := clone.Header.Get(supportref.Header)
	if !supportref.Valid(reference) {
		reference = supportref.FromContext(r.ambient(req.Context()))
	}
	if !supportref.Valid(reference) {
		reference = supportref.New()
	}
	clone.Header.Set(supportref.Header, reference)
	requestContext := supportref.WithContext(req.Context(), reference)
	clone = clone.WithContext(requestContext)
	component := "paperboat-cli"
	if r != nil {
		if value := r.component.Load(); value != nil {
			component = *value
		}
	}
	observed := &attemptFault{}
	observed.duration.Store(-1)
	requestContext = context.WithValue(requestContext, attemptFaultKey{}, observed)
	ctx, end := r.start(requestContext, component, t.operation, true)
	clone = clone.WithContext(ctx)
	if ref := supportref.FromContext(ctx); ref != "" && clone.Header.Get(supportref.Header) == "" {
		clone.Header.Set(supportref.Header, ref)
	}
	if span := sentry.SpanFromContext(ctx); span != nil {
		clone.Header.Set("sentry-trace", span.ToSentryTrace())
	}
	started := time.Now()
	response, err := t.base.RoundTrip(clone)
	if response == nil && err == nil {
		err = errors.New("control transport returned no response")
	}
	if response != nil {
		// Preserve the transport's recorded attempt context even when a custom
		// RoundTripper omits Request or supplies a different one.
		copy := *response
		copy.Request = clone
		response = &copy
		// Every Paperboat server answer, a refusal included, tells this process the server's clock.
		serverclock.Observe(response.Header.Get("Date"), started, time.Now())
	}
	observed.duration.Store(int64(time.Since(started)))
	outcome := "success"
	expected, _ := req.Context().Value(expectedStatusKey{}).(int)
	switch {
	case err != nil:
		outcome = "failed"
		if ctx.Err() != nil {
			outcome = "canceled"
		}
	case expected != 0 && response.StatusCode == expected:
		// An answer the caller asked for (WithExpectedStatus): no failure record, no rejected outcome.
	case response.StatusCode >= 500:
		outcome = "failed"
	case response.StatusCode >= 400:
		outcome = "rejected"
	}
	failed := err != nil || (response.StatusCode >= 400 && response.StatusCode != expected)
	if failed {
		observed.observed.Store(true)
	}
	if err != nil {
		r.ObserveFailure(ctx, component, t.operation, "control_request", "control_request_failed", err)
		err = RecordedHTTPFailure(err)
	} else if failed {
		r.ObserveFailure(ctx, component, t.operation, "control_request", "control_request_failed", responseFault(response.StatusCode))
	}
	end(outcome)
	return response, err
}

type expectedStatusKey struct{}

// WithExpectedStatus marks one HTTP status as an expected answer to the requests made with ctx: the owned transport
// records neither a failure nor a rejected outcome for it. For answers that are a normal state, not a fault: the
// config worker's 404 config_not_assigned, which most machines get on every fallback.
func WithExpectedStatus(ctx context.Context, status int) context.Context {
	return context.WithValue(ctx, expectedStatusKey{}, status)
}

type attemptFaultKey struct{}
type attemptFault struct {
	observed atomic.Bool
	duration atomic.Int64
}

type responseFault int

func (f responseFault) Error() string         { return "control request rejected" }
func (f responseFault) DiagnosticStatus() int { return int(f) }

func cleanAttributes(in map[string]attribute.Value, metric bool) map[string]attribute.Value {
	out := map[string]attribute.Value{}
	for k, v := range in {
		s := v.AsString()
		switch k {
		case "component":
			if safeComponent(s) {
				out[k] = attribute.StringValue(Component(s))
			}
		case "operation":
			out[k] = attribute.StringValue(Operation(s))
		case "outcome":
			out[k] = attribute.StringValue(Outcome(s))
		case "stage":
			if !metric && faultStage(s) == s {
				out[k] = v
			}
		case "cause":
			if !metric && ValidCause(s) {
				out[k] = v
			}
		case "error_type":
			if !metric && reporting.ValidErrorType(s) {
				out[k] = v
			}
		case "error_message":
			if message := redact.ExportErrorText(s); !metric && message != "" {
				out[k] = attribute.StringValue(message)
			}
		case "error_chain":
			if !metric && validTypeChain(s) {
				out[k] = v
			}
		case "errno":
			if !metric && validErrno(s) {
				out[k] = v
			}
		case "source_file":
			if !metric && reporting.ValidSourceFile(s) {
				out[k] = v
			}
		case "source_function":
			if !metric && s != "" && reporting.SafeSourceFunction(s) == s {
				out[k] = v
			}
		case "source_line":
			if !metric && validErrno(s) {
				out[k] = v
			}
		case "http_status":
			if !metric && validHTTPStatus(s) {
				out[k] = v
			}
		case "service_component":
			if !metric && ServiceComponent(s) == s {
				out[k] = v
			}
		case "dimension":
			if !metric && lifecycleDimension(s) == s {
				out[k] = v
			}
		case "code":
			if !metric && (s == "operation_failed" || s == "operation_rejected" || s == "operation_canceled" || s == "operation_succeeded" || s == "state_changed" || lifecycleCode(s) == s || faultCode(s) == s) {
				out[k] = v
			}
		case "sentry.release", "sentry.environment":
			if safeRelease(s) {
				out[k] = v
			}
		case "support_reference":
			if !metric && supportref.Valid(s) {
				out[k] = v
			}
		}
	}
	return out
}
func sanitizeLog(l *sentry.Log) *sentry.Log {
	if l == nil || l.Body != "paperboat.operation" {
		return nil
	}
	return &sentry.Log{Timestamp: l.Timestamp, TraceID: l.TraceID, SpanID: l.SpanID, Level: l.Level, Severity: l.Severity, Body: l.Body, Attributes: cleanAttributes(l.Attributes, false)}
}
func (r *Reporter) sanitizeMetric(m *sentry.Metric) *sentry.Metric {
	if m == nil {
		return nil
	}
	attrs := cleanAttributes(m.Attributes, true)
	if m.Name == FailureMetric {
		failureAttributes(m.Attributes, attrs)
	} else if m.Name != "paperboat.operation.count" && m.Name != "paperboat.operation.duration" {
		r.mu.Lock()
		schema, ok := r.metricSchema[m.Name]
		if !ok {
			r.mu.Unlock()
			return nil
		}
		for key, values := range schema {
			v, present := m.Attributes["dimension."+key]
			if !present || !values[v.AsString()] {
				r.mu.Unlock()
				return nil
			}
			attrs["dimension."+key] = v
		}
		r.mu.Unlock()
	}
	m.Attributes = attrs
	m.TraceID = sentry.TraceID{}
	m.SpanID = sentry.SpanID{}
	return m
}
func sanitizeTransaction(e *sentry.Event, _ *sentry.EventHint) *sentry.Event {
	if e == nil {
		return nil
	}
	tags := map[string]string{}
	for k, v := range e.Tags {
		switch k {
		case "component":
			if safeComponent(v) {
				tags[k] = Component(v)
			}
		case "operation":
			tags[k] = Operation(v)
		case "outcome":
			tags[k] = Outcome(v)
		case "support_reference", "bugreport_reference":
			if supportref.Valid(v) {
				tags[k] = v
			}
		}
	}
	contexts := safeTraceContext(e.Contexts)
	if trace := contexts["trace"]; trace != nil {
		trace["op"] = "paperboat.operation"
		trace["status"] = safeSpanStatus(e.Contexts["trace"]["status"])
		if parent, ok := e.Contexts["trace"]["parent_span_id"].(sentry.SpanID); ok {
			trace["parent_span_id"] = parent
		}
	}
	for _, s := range e.Spans {
		s.Description = Operation(s.Description)
		s.Data = nil
		s.Tags = nil
		s.Op = "paperboat.operation"
		s.Status = safeSpanStatus(s.Status)
	}
	return &sentry.Event{Type: e.Type, EventID: e.EventID, Timestamp: e.Timestamp, StartTime: e.StartTime, Transaction: Operation(e.Transaction), Release: e.Release, Environment: e.Environment, Platform: "go", Contexts: contexts, Tags: tags, Spans: e.Spans}
}

func environment() string {
	v := os.Getenv("PB_SENTRY_ENVIRONMENT")
	if v == "" {
		v = buildinfo.DefaultSentryEnvironment
	}
	if v == "" {
		return "production"
	}
	if safeRelease(v) {
		return v
	}
	return "unknown"
}
func safeTraceContext(in map[string]sentry.Context) map[string]sentry.Context {
	trace := in["trace"]
	id, ok := trace["trace_id"].(sentry.TraceID)
	span, okSpan := trace["span_id"].(sentry.SpanID)
	if !ok || !okSpan {
		return nil
	}
	return map[string]sentry.Context{"trace": {"trace_id": id, "span_id": span}}
}

func operationCode(outcome string) string {
	switch outcome {
	case "success":
		return "operation_succeeded"
	case "failed":
		return "operation_failed"
	case "rejected":
		return "operation_rejected"
	case "canceled":
		return "operation_canceled"
	}
	return "state_changed"
}

func safeSpanStatus(value any) sentry.SpanStatus {
	switch value {
	case sentry.SpanStatusOK, "ok":
		return sentry.SpanStatusOK
	case sentry.SpanStatusCanceled, "cancelled":
		return sentry.SpanStatusCanceled
	case sentry.SpanStatusPermissionDenied, "permission_denied":
		return sentry.SpanStatusPermissionDenied
	case sentry.SpanStatusInternalError, "internal_error":
		return sentry.SpanStatusInternalError
	}
	return sentry.SpanStatusUndefined
}
func lifecycleCode(code string) string {
	switch code {
	case "ready", "stopped", "recovered", "approval_pending", "identity_renewed", "start_failed", "start_canceled", "start_deadline", "shutdown_failed", "shutdown_canceled", "shutdown_deadline", "rollback_failed", "rollback_canceled", "rollback_deadline", "route_state", "route_stale":
		return code
	}
	return "lifecycle_state"
}
func (r *Reporter) Lifecycle(ctx context.Context, dimension, name, code, outcome string) {
	ctx = context.WithValue(ctx, lifecycleDimensionKey{}, lifecycleDimension(dimension))
	operation := Operation(name)
	if operation == "command" {
		operation = "runtime_lifecycle"
	}
	code = lifecycleCode(code)
	ctx = context.WithValue(ctx, lifecycleCodeKey{}, code)
	r.Observe(ctx, "paperboat-daemon", operation, outcome, -1)
	if outcome == "failed" {
		r.Capture(ctx, "paperboat-daemon", code)
	}
}

type lifecycleCodeKey struct{}

type lifecycleDimensionKey struct{}

func lifecycleDimension(value string) string {
	switch value {
	case "service", "edge", "config", "route", "origin", "dns", "certificate", "access", "update":
		return value
	}
	return "unknown"
}

type lifecycleComponentKey struct{}

// ServiceComponent returns a finite, payload-free runtime component label.
func ServiceComponent(s string) string { return serviceComponent(s) }

func serviceComponent(s string) string {
	switch s {
	case "storage", "file_transfer_cleanup", "inspector_retention", "authorization", "tunnel_recovery", "tunnel_enrollment", "peer_transport", "runtime_observation", "edge", "control_plane", "sessions", "config_sync", "protocol", "managed_ssh_authority", "tunnel_manager", "worker_lifecycle", "runtime_attachment":
		return s
	}
	return "unknown"
}
func (r *Reporter) ServiceLifecycle(ctx context.Context, component, stage string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(ctx, lifecycleComponentKey{}, ServiceComponent(component))
	prefix := "start"
	if stage == "component_shutdown" {
		prefix = "shutdown"
	} else if stage == "component_rollback" {
		prefix = "rollback"
	}
	code, outcome := "ready", "success"
	if prefix != "start" {
		code = "stopped"
	}
	if err != nil {
		// A refusal made locally and already explained is no failure of this component (see ObserveFailure).
		if diagnosticlog.QuietFailure(err) {
			return
		}
		fault := ProjectFault(r.ambient(ctx), "paperboat-daemon", stage, stage, prefix+"_failed", err)
		switch fault.Cause {
		case "context_canceled":
			fault.Code = prefix + "_canceled"
		case "deadline_exceeded":
			fault.Code = prefix + "_deadline"
		}
		r.captureFault(ctx, fault, true, false)
		return
	}

	r.Lifecycle(ctx, "service", stage, code, outcome)
}

// UserAgent is what every pb process sends to the Paperboat server.
func UserAgent() string { return "paperboat/" + buildinfo.Version }

var paperboatTransport = sync.OnceValue(func() http.RoundTripper {
	config := httptransport.DevelopmentConfig()
	config.UserAgent = UserAgent()
	if transport, err := httptransport.New(config); err == nil {
		return transport
	}
	return httptransport.Default()
})

func defaultPaperboatTransport() http.RoundTripper { return paperboatTransport() }
