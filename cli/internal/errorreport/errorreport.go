// Package errorreport provides Paperboat's deliberately narrow Sentry boundary.
// Callers supply only a stable classification and support reference; raw error text,
// commands, request data, URLs, logs, breadcrumbs, and local values are never accepted.
package errorreport

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/reporting"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	maximumPerMinute = 3 // explicit failure reports; log events are counted apart (reporting.LogEventBurst)
	queueCapacity    = maximumPerMinute + reporting.LogEventBurst
	flushLimit       = 2 * time.Second
)

// DefaultTracesSampleRate is 0 (a bug report recording raises it to 1 for its duration, recording.go): pb sends no transactions unless PB_SENTRY_TRACES_SAMPLE_RATE is set. Routine control requests are
// started sampled whatever the rate (signals.go start), 1 in DefaultSuccessSampleEvery of them kept, so every daemon would send about
// 0.06 tx/s and a fleet of thousands would exceed GlitchTip's 0.2 tx/s on its own. The failures, support references, logs and metrics
// do not need a transaction: the operation's outcome and duration are already in its metrics.
const DefaultTracesSampleRate = 0

type Reporter struct {
	// buildDSN is the build's reporting address (buildinfo.DefaultSentryDSN) when the reporter was built: its sampler
	// tick re-reads the choice (ApplyChoice) and must not read the package variable from its goroutine.
	buildDSN                 string
	ambientReference         atomic.Pointer[string]
	snapshotDropped          atomic.Uint64
	snapshotCursor           int
	metricsSent              map[string]float64
	metricsRefreshedAt       time.Time
	component                atomic.Pointer[string]
	sources                  []func() []MetricSample
	metricSchema             map[string]map[string]map[string]bool
	samplerStop, samplerDone chan struct{}
	client                   *sentry.Client
	mu                       sync.Mutex
	explicit                 reporting.MinuteCounter // under mu
	logs, metrics            bool
	sentLines                map[string]time.Time // repeatedLine, under mu
	rate                     float64
	limits                   [3]signalLimit // under mu
	fence                    reporting.Fence
	httpFailures             atomic.Uint64
	refusal                  atomic.Pointer[string] // the last export the tracker answered non-2xx, "429:error_usage_exceeded"; nil after an accepted one
	failures                 failureTally
	errorsLimited            atomic.Uint64
	flood                    *reporting.FloodGuard
	// disabled is the live off switch (see ApplyChoice); choiceMu keeps two re-reads from storing out of order.
	disabled atomic.Bool
	// server is the person's own server while reports go there instead of our tracker (own_server.go); nil or "" is ours.
	server           atomic.Pointer[string]
	choiceMu         sync.Mutex
	hold             *exitHold               // the SDK's HTTP layer: see FlushHandingOff
	forward          forwarder               // envelopes local CLI processes handed over: see AcceptHandoff
	handoffWindow    reporting.MinuteCounter // the minute handoffEnvelopes and handoffBytes count accepted hand-offs in; under mu
	handoffEnvelopes int
	handoffBytes     int
	forwardClosed    bool
	sampling         routineSampler
}

// DefaultReportingOn is whether a build with an embedded DSN reports when the user made no choice.
// Flip it to false to make automatic reporting opt-in.
const DefaultReportingOn = true

// ReportingChoice says whether automatic reporting is on and where that choice came from: "env"
// (PB_TELEMETRY or PB_SENTRY_ENABLED), "config" (pb config set telemetry), "default",
// "other_server" (not our server: reports go there, or are off because this computer also uses
// another), "unknown_server" (off: nothing says yet which server), or "unavailable" (no reporting
// address: dev and test builds). An unrecognised env value turns it off.
func ReportingChoice() (on bool, source string) {
	on, source, _ = reportingChoice(buildinfo.DefaultSentryDSN)
	return on, source
}

// reportingChoice is ReportingChoice for a build whose reporting address is buildDSN, with the server that is not ours
// the reports go to; "" is our tracker, or the address of the person's own in PB_SENTRY_DSN. Reports never go to us
// from a computer that uses another server, whatever the person chose.
func reportingChoice(buildDSN string) (on bool, source, server string) {
	on, source = chosenReporting(buildDSN)
	if app := appServer.Load(); app != nil {
		return on, source, *app
	}
	if !on || os.Getenv("PB_SENTRY_DSN") != "" {
		return on, source, ""
	}
	server, where, ours := reportServer()
	switch {
	case server != "" && source == "default":
		return on, where, server
	case server != "":
		return on, source, server
	case !ours || source == "default" && where != "":
		return false, where, ""
	}
	return on, source, ""
}

// chosenReporting is the person's choice, wherever the reports go.
func chosenReporting(buildDSN string) (on bool, source string) {
	switch os.Getenv("PB_TELEMETRY") {
	case "1", "true", "on":
		return true, "env"
	case "0", "false", "off":
		return false, "env"
	case "":
	default:
		return false, "env"
	}
	switch os.Getenv("PB_SENTRY_ENABLED") {
	case "true":
		return true, "env"
	case "false":
		return false, "env"
	case "":
	default:
		return false, "env"
	}
	switch config.TelemetrySetting(command.Load().config) {
	case "on":
		return buildDSN != "" || os.Getenv("PB_SENTRY_DSN") != "", "config"
	case "off":
		return false, "config"
	}
	if buildDSN == "" {
		return false, "unavailable"
	}
	return DefaultReportingOn, "default"
}

// command is this process's --server and --config: replaced as a whole, since a reporter's tick reads it.
var command atomic.Pointer[commandFlags]

type commandFlags struct{ server, config string }

func init() { command.Store(&commandFlags{}) }

// readInstall and readRegistered are replaced by tests.
var (
	readInstall    = statedir.ReadInstall
	readRegistered = func() (string, error) { return identity.RegisteredServer(statedir.RuntimeDir()) }
)

// UseCommand takes the server and the config file this process was started with. Call it before FromEnvironment, and
// ApplyChoice after a later call.
func UseCommand(args []string) {
	flags := &commandFlags{}
	defer command.Store(flags)
	for i, arg := range args {
		if arg == "--" {
			return
		}
		name, value, given := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if arg == name || name != "server" && name != "config" { // no flag, or another one
			continue
		}
		if !given && i+1 < len(args) {
			value = args[i+1]
		}
		if name == "server" {
			flags.server = value
		} else {
			flags.config = value
		}
	}
}

// reportServer finds the server this process works with: the first of the command's, a container's environment's, the
// enrollment's, the install record's and the one a sign-in or pairing saved. server is it when it is not ours. ours is
// whether nothing says that a server which is not ours is used here. where is the source ReportingChoice gives, "" when
// it is certainly our server.
func reportServer() (server, where string, ours bool) {
	flags := command.Load()
	cfg, err := config.Load(flags.config)
	if err != nil {
		return "", "unknown_server", false
	}
	// The install record is root's alone: the local daemon, hostd, the worker and pb run as the login user and go by
	// the other sources.
	install, err := readInstall()
	unreadable := errors.Is(err, fs.ErrPermission)
	if err != nil && !errors.Is(err, statedir.ErrNotInstalled) && !unreadable {
		return "", "unknown_server", false
	}
	registered, err := readRegistered()
	if err != nil {
		return "", "unknown_server", false
	}
	named := []string{flags.server, os.Getenv("PAPERBOAT_CONTROL_URL"), registered, install.ControlURL}
	if cfg.ServerSaved() {
		named = append(named, cfg.ServerURL)
	}
	where = "unknown_server"
	for _, name := range named {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if origin(name) != origin(buildinfo.DefaultServerURL) {
			if where == "" { // ours is the one in use here
				return "", "other_server", false
			}
			server, err := config.NormalizeServerURL(name)
			if err != nil {
				return "", "other_server", false
			}
			return server, "other_server", false
		}
		where = ""
	}
	return "", where, where == "" || !unreadable
}

// ConfigPath is the --config this process was started with, or "".
func ConfigPath() string { return command.Load().config }

// OwnServer is whether reports go to the person's own server instead of ours.
func (r *Reporter) OwnServer() bool {
	if r == nil {
		return false
	}
	server := r.server.Load()
	return server != nil && *server != ""
}

// SameServer is whether two addresses name one server.
func SameServer(a, b string) bool { return a != "" && origin(a) == origin(b) }

func origin(address string) string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" && u.Scheme == "https" {
		port = "443"
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func FromEnvironment() *Reporter {
	enabled, source, server := reportingChoice(buildinfo.DefaultSentryDSN)
	if !enabled && source != "config" && source != "other_server" && source != "unknown_server" { // these change while pb runs: built gated, so reports start without a restart
		return &Reporter{}
	}
	logs, logsOK := signalFlag("PB_SENTRY_LOGS_ENABLED", true)
	metrics, metricsOK := signalFlag("PB_SENTRY_METRICS_ENABLED", true)
	if !logsOK || !metricsOK {
		return &Reporter{}
	}
	dsn, release := strings.TrimSpace(os.Getenv("PB_SENTRY_DSN")), strings.TrimSpace(os.Getenv("PB_SENTRY_RELEASE"))
	if dsn == "" {
		dsn = buildinfo.DefaultSentryDSN
	}
	if release == "" {
		release = buildinfo.DefaultSentryRelease
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" || !safeRelease(release) {
		return &Reporter{}
	}
	transport := sentry.NewHTTPTransport()
	transport.BufferSize = queueCapacity
	transport.Timeout = flushLimit
	rate := float64(DefaultTracesSampleRate)
	if raw := os.Getenv("PB_SENTRY_TRACES_SAMPLE_RATE"); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || value < 0 || value > 1 || math.IsNaN(value) {
			return &Reporter{}
		}
		rate = value
	}
	every, ok := successSampleEvery()
	if !ok {
		return &Reporter{}
	}
	r := newSignalReporter(dsn, release, transport, logs, metrics, rate)
	r.server.Store(&server)
	r.disabled.Store(!enabled)
	r.sampling.every = every
	return r
}

func newSignalReporter(dsn, release string, transport sentry.Transport, logs, metrics bool, rate float64) *Reporter {
	r := &Reporter{buildDSN: buildinfo.DefaultSentryDSN, flood: reporting.NewFloodGuard(""), logs: logs, metrics: metrics, rate: rate, metricSchema: make(map[string]map[string]map[string]bool), sampling: routineSampler{every: DefaultSuccessSampleEvery}}
	// offGate sits below the hold: held envelopes and the daemon's forwarding go through it too, so nothing leaves while telemetry is off.
	r.hold = &exitHold{next: offGate{next: sdkHTTPObserver{next: &http.Transport{Proxy: httptransport.ProxyFunc(httptransport.DefaultProxySource())}, failures: &r.httpFailures, refusal: &r.refusal}, off: &r.disabled, server: &r.server}}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn: dsn, Release: release, Environment: environment(), Transport: transport,
		AttachStacktrace: false, EnableTracing: true, TracesSampleRate: rate, // spans start only when the rate or a recording window asks (start)
		MaxSpans: 64, BeforeSendLog: sanitizeLog, BeforeSendMetric: r.sanitizeMetric, BeforeSendTransaction: sanitizeTransaction, MaxBreadcrumbs: 0,
		BeforeSend: sanitize, DisableTelemetryBuffer: true,
		DataCollection: &sentry.DataCollection{
			UserInfo: sentry.Set(false), HTTPBodies: []sentry.BodyType{},
			Cookies:     &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff},
			HTTPHeaders: &sentry.HeaderCollectionConfig{Request: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}, Response: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff}},
			QueryParams: &sentry.KeyValueCollectionBehavior{Mode: sentry.CollectionOff},
		},
		// The client's proxy choice (administrator, environment, OS proxy including PAC), observing only response
		// status and network failure at the SDK's export boundary.
		HTTPTransport: r.hold,
		Integrations:  func([]sentry.Integration) []sentry.Integration { return nil },
	})
	if err != nil {
		return &Reporter{}
	}
	client.Transport = router{Transport: client.Transport, server: &r.server, own: &ownServer{off: &r.disabled}} // after NewClient, which looks for its own transport type
	r.client = client
	// Always run: its tick also re-reads the telemetry choice, which the daemon's other service processes hear only there.
	r.samplerStop = make(chan struct{})
	r.samplerDone = make(chan struct{})
	go r.runMetrics(samplerInterval) // read here, not in the goroutine: a reporter's interval is fixed when it is built
	return r
}

// PersistFloodState keeps the repeated-error limits in path (its directory must exist), so a daemon that crashes and
// is restarted by its service manager every few seconds does not get a fresh allowance per process.
func (r *Reporter) PersistFloodState(path string) {
	if r != nil && r.flood != nil {
		r.flood.SetPath(path)
	}
}

// Enabled is whether this reporter would send now: it has a client, the choice is on and it is not shutting down.
func (r *Reporter) Enabled() bool {
	return r != nil && r.client != nil && !r.disabled.Load() && !r.fence.Closed()
}

func (r *Reporter) Capture(ctx context.Context, component, classification string) {
	if !safeComponent(component) || !safeClassification(classification) || !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	admitted, suppressed := r.flood.Admit(component + "/" + classification)
	if !admitted || !r.admit(time.Now()) {
		return
	}
	ctx = r.context(ctx)
	event := sentry.NewEvent()
	event.Level = sentry.LevelError
	event.Exception = []sentry.Exception{{Type: classification, Stacktrace: safeStack(2)}}
	event.Tags = map[string]string{"component": Component(component)}
	if suppressed > 0 {
		event.Tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	if value, ok := ctx.Value(lifecycleComponentKey{}).(string); ok {
		event.Tags["service_component"] = serviceComponent(value)
	}
	if span := sentry.SpanFromContext(ctx); span != nil {
		event.Contexts = map[string]sentry.Context{"trace": {"trace_id": span.TraceID, "span_id": span.SpanID}}
	}
	if reference := supportref.FromContext(ctx); reference != "" {
		event.Tags["support_reference"] = reference
	}
	r.client.CaptureEvent(event, nil, nil)
}

// Flush stops the metric sampler, then closes the SDK within one shutdown budget (see reporting.Fence). What a
// process held for hand-off (HoldForHandoff) is posted here.
func (r *Reporter) Flush(ctx context.Context) {
	if r == nil || r.client == nil {
		return
	}
	r.flushHolding(ctx)
	if r.hold != nil {
		if held := r.hold.take(true); len(held) > 0 {
			r.hold.send(ctx, held)
		}
		r.hold.wait(ctx) // a release the timer started during the flush
	}
}

// flushHolding is the flush itself; a request the process holds is neither sent nor lost by it.
func (r *Reporter) flushHolding(ctx context.Context) {
	// Envelopes a local CLI process handed over are sent before this one closes; none is accepted after this.
	r.mu.Lock()
	r.forwardClosed = true
	r.mu.Unlock()
	r.waitForwards(ctx)
	r.fence.Close(ctx, flushLimit, r.stopSampler, func(flushCtx context.Context) bool {
		// Every admitted submission finished before this runs. Sources run outside
		// the fence, so a stuck registry cannot hold it.
		flushed := r.client.FlushWithContext(flushCtx)
		r.client.Close()
		return flushed
	})
}

// stopSampler stops the metric sampler and reports whether it finished in time.
func (r *Reporter) stopSampler(ctx context.Context) bool {
	if r.samplerStop == nil {
		return true
	}
	close(r.samplerStop)
	select {
	case <-r.samplerDone:
		return true
	case <-ctx.Done():
		return false
	}
}

// FlushStatus reports local SDK lifecycle state. Drained means queued attempts
// finished; it does not establish successful HTTP responses or SaaS ingestion.
func (r *Reporter) FlushStatus() string {
	if r == nil || r.client == nil {
		return "disabled"
	}
	return r.fence.Status()
}

// SDKSubmissionsDropped counts submissions refused by the shutdown fence. SDK
// internal queue/network losses remain separate from this local count.
func (r *Reporter) SDKSubmissionsDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.fence.Dropped()
}

// SDKHTTPFailures counts failed export HTTP attempts, not lost signals. A
// successful response is also not proof of final ingestion by Sentry.
func (r *Reporter) SDKHTTPFailures() uint64 {
	if r == nil {
		return 0
	}
	return r.httpFailures.Load()
}

// ExportRefusal is why the tracker last refused an export, as "<status>" or "<status>:<reason>" (the
// reason code of its rate-limit header); "" when the last answer was accepted or there was none.
// Without it a quiet tracker looks the same as a rejected quota or key.
func (r *Reporter) ExportRefusal() string {
	if r == nil {
		return ""
	}
	if refusal := r.refusal.Load(); refusal != nil {
		return *refusal
	}
	return ""
}

type sdkHTTPObserver struct {
	next     http.RoundTripper
	failures *atomic.Uint64
	refusal  *atomic.Pointer[string]
}

func (t sdkHTTPObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if err != nil || response == nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		t.failures.Add(1)
	}
	if err == nil && response != nil { // a network error says nothing about the tracker's answer
		t.refusal.Store(reporting.Refusal(response))
	}
	return response, err
}

// ErrorsFloodLimited counts error events the repeated-error limit held back in this process.
func (r *Reporter) ErrorsFloodLimited() uint64 {
	if r == nil {
		return 0
	}
	return r.flood.Suppressed()
}

// ErrorsRateLimited counts error events refused by the per-minute limit.
func (r *Reporter) ErrorsRateLimited() uint64 {
	if r == nil {
		return 0
	}
	return r.errorsLimited.Load()
}

func (r *Reporter) beginSubmit(sampler bool) bool {
	return r != nil && r.client != nil && !r.disabled.Load() && r.fence.Begin(sampler)
}

func safeRelease(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._+-:", c)) {
			return false
		}
	}
	return true
}

func (r *Reporter) admit(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.explicit.Take(now, maximumPerMinute, 1) {
		r.errorsLimited.Add(1)
		return false
	}
	return true
}

func safeClassification(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if character != '_' && (character < 'a' || character > 'z') {
			return false
		}
	}
	return true
}

func safeStack(skip int) *sentry.Stacktrace {
	pcs := make([]uintptr, 24)
	n := runtime.Callers(skip+2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	result := make([]sentry.Frame, 0, n)
	for {
		frame, more := frames.Next()
		function := frame.Function
		if slash := strings.LastIndex(function, "/"); slash >= 0 {
			function = function[slash+1:]
		}
		result = append(result, sentry.Frame{Function: function, Filename: reporting.SafeSourceFile(frame.File), Lineno: frame.Line, InApp: true})
		if !more {
			break
		}
	}
	return &sentry.Stacktrace{Frames: result}
}

func sanitize(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
	if event == nil || len(event.Exception) != 1 || !safeClassification(event.Exception[0].Type) {
		return nil
	}
	tags := map[string]string{}
	for _, key := range []string{"component", "support_reference", "service_component"} {
		if value := event.Tags[key]; value != "" {
			tags[key] = value
		}
	}
	for _, key := range []string{"operation", "stage", "code", "cause", "error_type"} {
		value := event.Tags[key]
		valid := key == "operation" && Operation(value) == value || key == "stage" && faultStage(value) == value || key == "code" && faultCode(value) == value || key == "cause" && ValidCause(value) || key == "error_type" && reporting.ValidErrorType(value)
		if valid && value != "" {
			tags[key] = value
		}
	}
	if value := event.Tags["source_file"]; reporting.ValidSourceFile(value) {
		tags["source_file"] = value
	}
	if value := event.Tags["source_function"]; value != "" && reporting.SafeSourceFunction(value) == value {
		tags["source_function"] = value
	}
	if value := event.Tags["source_line"]; validErrno(value) {
		tags["source_line"] = value
	}
	if value := event.Tags["readiness_probe"]; ReadinessProbe(value) != "" {
		tags["readiness_probe"] = value
	}
	if value := event.Tags["http_status"]; validHTTPStatus(value) {
		tags["http_status"] = value
	}
	if value := event.Tags["errno"]; value != "" {
		if number, err := strconv.ParseUint(value, 10, 32); err == nil && number != 0 {
			tags["errno"] = strconv.FormatUint(number, 10)
		}
	}
	if message := redact.ExportErrorText(event.Tags["error_message"]); message != "" {
		tags["error_message"] = message
	}
	if value := event.Tags["suppressed_events"]; validErrno(value) {
		tags["suppressed_events"] = value
	}
	if value := event.Tags["error_chain"]; value != "" {
		types := strings.Split(value, ",")
		valid := len(types) <= 8
		for _, name := range types {
			valid = valid && reporting.ValidErrorType(name)
		}
		if valid {
			tags["error_chain"] = value
		}
	}
	cause := ""
	if ValidCause(event.Exception[0].Value) {
		cause = event.Exception[0].Value
	}
	var fingerprint []string
	if tags["stage"] != "" && tags["code"] != "" && tags["cause"] != "" {
		fingerprint = []string{"{{ default }}", tags["component"], tags["stage"], tags["code"], tags["cause"]}
	}
	var frames []sentry.Frame
	if stack := event.Exception[0].Stacktrace; stack != nil {
		for _, frame := range stack.Frames {
			frames = append(frames, sentry.Frame{Function: frame.Function, Filename: reporting.SafeSourceFile(frame.Filename), Lineno: frame.Lineno, InApp: true})
		}
	}
	clean := &sentry.Event{EventID: event.EventID, Timestamp: event.Timestamp, Level: sentry.LevelError, Release: event.Release, Environment: event.Environment, Contexts: safeTraceContext(event.Contexts), Platform: "go", Tags: tags, Fingerprint: fingerprint, Exception: []sentry.Exception{{Type: event.Exception[0].Type, Value: cause, Stacktrace: &sentry.Stacktrace{Frames: frames}}}}
	if event.Tags["outcome"] == recoveredOutcome && event.Level == sentry.LevelInfo {
		clean.Tags["outcome"], clean.Level = recoveredOutcome, sentry.LevelInfo
	}
	// A log event has no stack of its own: it is titled and grouped by its source line, cause and error type.
	if tags["code"] == logCode {
		reporting.FinishLogEvent(clean, event)
	}
	return clean
}

func signalFlag(name string, defaultValue bool) (bool, bool) {
	switch os.Getenv(name) {
	case "":
		return defaultValue, true
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}
