package errorreport

import (
	"context"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Fault contains only producer-owned classifications and metadata derived from
// error types, and ErrorMessage, the error's text as redact.ErrorText reduces it: the programs' own wording and IP
// addresses. It never contains a credential, email address, user or resource name, or payload.
type Fault struct {
	Component, Operation, Stage, Code, Cause, ErrorType, SupportReference string
	ServiceComponent                                                      string
	SourceFile, SourceFunction                                            string
	SourceLine                                                            int
	Outcome, Severity                                                     string
	ErrorChain                                                            []string
	Errno                                                                 int
	HTTPStatus                                                            int
	ErrorMessage                                                          string
	// PeerResetOnly: every terminal branch of the error is a peer reset or an orderly end of the stream.
	PeerResetOnly bool
	// ExpectedOnly: every terminal branch has an expected cause (reporting.ExpectedCause).
	ExpectedOnly bool
	// ReadinessProbe names the pairing readiness probe that never came up (ReadinessProbe vocabulary), or "".
	ReadinessProbe string
	// event is the exception event captureFault sent for this fault, which a streak's recovery sends again.
	event *sentry.Event
}

// ReadinessProbe returns value when it is one of the pairing readiness probes, else "".
func ReadinessProbe(value string) string {
	switch value {
	case "helper_health", "worker_generation", "server_heartbeat", "system_service_scope", "updater_socket":
		return value
	}
	return ""
}

type faultObserver struct{ observe func(context.Context, Fault) }

var localFaultObserver atomic.Pointer[faultObserver]

// InstallFaultObserver binds the process-owned nonblocking local recorder. The
// callback must only enqueue safe metadata; it must not perform disk/network I/O.
func InstallFaultObserver(observe func(context.Context, Fault)) func() {
	var next *faultObserver
	if observe != nil {
		next = &faultObserver{observe: observe}
	}
	previous := localFaultObserver.Swap(next)
	return func() { localFaultObserver.CompareAndSwap(next, previous) }
}

// ProjectFault traverses at most sixteen error nodes, including joined errors.
// The finite traversal also handles cyclic wrappers. Its reference is the one a producer in err recorded the failure
// under (supportref.FromError), else ctx's, else a new one: one failure is found under one reference everywhere.
func ProjectFault(ctx context.Context, component, operation, stage, code string, err error) (f Fault) {
	if err == nil || !safeComponent(component) || !safeClassification(stage) || !safeClassification(code) {
		return Fault{}
	}
	f = Fault{Component: Component(component), Operation: Operation(operation), Stage: faultStage(stage), Code: faultCode(code), Cause: "internal", ErrorType: "error", SupportReference: supportref.FromContext(ctx), Outcome: "failed", Severity: "error"}
	if ctx != nil {
		if value, ok := ctx.Value(lifecycleComponentKey{}).(string); ok {
			f.ServiceComponent = serviceComponent(value)
		}
	}
	if f.SupportReference == "" {
		f.SupportReference = supportref.New()
	}
	// Error implementations are outside the reporter's ownership. A broken
	// diagnostic method or Unwrap must not interrupt cleanup or suppress the
	// failure. Keep its reference and classify an incomplete projection as a fault.
	defer func() {
		if recover() != nil {
			f.Cause, f.ErrorType = "internal", "error"
			f.Outcome, f.Severity = "failed", "error"
			f.Errno, f.HTTPStatus = 0, 0
		}
	}()
	if reference := supportref.FromError(err); reference != "" {
		f.SupportReference = reference
	}
	p := reporting.Project(err, reporting.Options{Classify: []reporting.NodeClassifier{remoteCause}, Visit: func(current error) {
		if staged, ok := current.(interface{ DiagnosticStage() string }); ok {
			if stage := faultStage(staged.DiagnosticStage()); stage != "unknown" {
				f.Stage = stage
			}
		}
		if probe, ok := current.(interface{ DiagnosticReadinessProbe() string }); ok && f.ReadinessProbe == "" {
			f.ReadinessProbe = ReadinessProbe(probe.DiagnosticReadinessProbe())
		}
		if coded, ok := current.(interface{ DiagnosticCode() string }); ok {
			if code := faultCode(coded.DiagnosticCode()); code != "internal_failure" {
				f.Code = code
			}
		}
	}})
	f.Cause, f.ErrorType, f.ErrorChain, f.Errno, f.HTTPStatus = p.Cause, p.ErrorType, p.ErrorChain, p.Errno, p.HTTPStatus
	f.ErrorMessage = reporting.ErrorMessage(err)
	f.PeerResetOnly, f.ExpectedOnly = p.PeerResetOnly, p.ExpectedOnly
	if p.Rejected {
		f.Outcome, f.Severity = "rejected", "warning"
	}
	if f.Cause == "context_canceled" {
		f.Outcome, f.Severity = "canceled", "info"
	}
	return f
}

// remoteCause reads the cause a remote or protected diagnostic carries, if it is in the finite vocabulary.
func remoteCause(err error) (string, int, int) {
	if remote, ok := err.(interface {
		DiagnosticCause() string
		DiagnosticErrno() int
	}); ok {
		cause, number := remote.DiagnosticCause(), remote.DiagnosticErrno()
		if ValidCause(cause) && number >= 0 && number <= 65535 {
			rank := 60
			switch cause {
			case "context_canceled":
				rank = 1
			case "internal":
				rank = 2
			case "deadline_exceeded":
				rank = 90
			}
			return cause, number, rank
		}
	}
	return "", 0, 0
}

// ValidCause validates the finite cause vocabulary used by local and protected wire diagnostics.
func ValidCause(cause string) bool { return clientreport.ValidCause(cause) }

// CaptureFailure preserves local evidence independently of export configuration
// and quotas. The returned fault carries the same reference as the Sentry event.
func (r *Reporter) CaptureFailure(ctx context.Context, component, operation, stage, code string, err error) Fault {
	ctx = r.ambient(ctx)
	f, _ := r.captureFault(ctx, ProjectFault(ctx, component, operation, stage, code, err), true, false)
	return f
}

// CaptureLasting is CaptureFailure for a failure that has gone on for several attempts: it is sent even when its cause
// is an expected one (a timeout, a failed name lookup), because that it does not end is the fault.
func (r *Reporter) CaptureLasting(ctx context.Context, component, operation, stage, code string, err error) Fault {
	ctx = r.ambient(ctx)
	fault := ProjectFault(ctx, component, operation, stage, code, err)
	if diagnosticlog.QuietFailure(err) {
		return fault
	}
	fault, _ = r.captureFault(ctx, fault, true, true)
	return fault
}

// CaptureSetupFailure is CaptureFailure for the terminal failure of an install, sign-in or pairing command: it is
// sent as an exception even when it was classified as a refusal, because the user was given its support reference to
// share and support must be able to find it (2026.12.01.1 macOS: support_e53725b7 had no event at all).
func (r *Reporter) CaptureSetupFailure(ctx context.Context, component, operation, stage, code string, err error) Fault {
	ctx = r.ambient(ctx)
	fault := ProjectFault(ctx, component, operation, stage, code, err)
	if fault.Outcome == "rejected" {
		fault.Outcome, fault.Severity = "failed", "error"
	}
	fault, _ = r.captureFault(ctx, fault, true, true)
	return fault
}

// ObserveFailure records an attempt without creating an exception. The final
// failure owner uses CaptureFailure when an unexpected fault requires capture.
func (r *Reporter) ObserveFailure(ctx context.Context, component, operation, stage, code string, err error) Fault {
	ctx = r.ambient(ctx)
	fault := ProjectFault(ctx, component, operation, stage, code, err)
	// A refusal made locally and already explained (a revoked identity waiting out its backoff, controlbackoff) is
	// not a new failure: recording each held-back retry of every runtime loop is the burst this prevents (X-41: 84
	// events in the minute after a revoke on Windows, bound 45).
	if diagnosticlog.QuietFailure(err) {
		return fault
	}
	fault, _ = r.captureFault(ctx, fault, false, false)
	return fault
}

// ambient is ctx (Background for nil) carrying the process's support reference when it has none of its own.
func (r *Reporter) ambient(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if r != nil && supportref.FromContext(ctx) == "" {
		if reference := r.ambientReference.Load(); reference != nil {
			ctx = supportref.WithContext(ctx, *reference)
		}
	}
	return ctx
}

// captureFault records f and, when capture allows, sends it as an exception; sent says whether an event went out.
func (r *Reporter) captureFault(ctx context.Context, f Fault, capture, setup bool) (_ Fault, sent bool) {
	if f.Code == "" {
		return f, false
	}
	if pc, file, line, ok := runtime.Caller(2); ok && f.SourceFile == "" { // CaptureApp names its own
		f.SourceFile, f.SourceLine = reporting.SafeSourceFile(file), line
		if function := runtime.FuncForPC(pc); function != nil {
			f.SourceFunction = reporting.SafeSourceFunction(function.Name())
		}
	}
	ctx = supportref.WithContext(ctx, f.SupportReference)
	if observer := localFaultObserver.Load(); observer != nil {
		copy := f
		copy.ErrorChain = append([]string(nil), f.ErrorChain...)
		observer.observe(ctx, copy)
	}
	r.tallyFailure(f)
	if !r.beginSubmit(false) {
		return f, false
	}
	defer r.fence.End()
	ctx = r.context(ctx)
	if r.logs && r.admitSignal(0) {
		logger := sentry.NewLogger(ctx)
		logger.SetAttributes(attribute.String("component", f.Component), attribute.String("operation", f.Operation), attribute.String("outcome", f.Outcome), attribute.String("stage", f.Stage), attribute.String("code", f.Code), attribute.String("cause", f.Cause), attribute.String("error_type", f.ErrorType), attribute.String("support_reference", f.SupportReference))
		if f.ServiceComponent != "" {
			logger.SetAttributes(attribute.String("service_component", f.ServiceComponent))
		}
		if f.ErrorMessage != "" {
			logger.SetAttributes(attribute.String("error_message", f.ErrorMessage))
		}
		if f.Errno != 0 {
			logger.SetAttributes(attribute.String("errno", strconv.Itoa(f.Errno)))
		}
		if f.HTTPStatus >= 400 && f.HTTPStatus <= 599 {
			logger.SetAttributes(attribute.String("http_status", strconv.Itoa(f.HTTPStatus)))
		}
		if len(f.ErrorChain) > 0 {
			logger.SetAttributes(attribute.String("error_chain", strings.Join(f.ErrorChain, ",")))
		}
		logger.SetAttributes(attribute.String("source_file", f.SourceFile), attribute.String("source_function", f.SourceFunction), attribute.String("source_line", strconv.Itoa(f.SourceLine)))
		if f.Severity == "info" {
			logger.Info().Emit("paperboat.operation")
		} else if f.Severity == "warning" {
			logger.Warn().Emit("paperboat.operation")
		} else {
			logger.Error().Emit("paperboat.operation")
		}
	}
	duration := int64(-1)
	if attempt, _ := ctx.Value(attemptFaultKey{}).(*attemptFault); attempt != nil {
		duration = attempt.duration.Load()
	}
	metricItems := uint64(1)
	if duration >= 0 {
		metricItems++
	}
	if r.metrics && r.admitSignalItems(1, metricItems) {
		meter := sentry.NewMeter(ctx)
		meter.SetAttributes(attribute.String("component", f.Component), attribute.String("operation", f.Operation), attribute.String("outcome", f.Outcome))
		meter.Count("paperboat.operation.count", 1)
		if duration >= 0 {
			meter.Distribution("paperboat.operation.duration", time.Duration(duration).Seconds(), sentry.WithUnit(sentry.UnitSecond))
		}
	}
	if !capture || !exceptionWorthy(f, setup) {
		return f, false
	}
	admitted, suppressed := r.flood.Admit(f.Component + "/" + f.Stage + "/" + f.Code + "/" + f.Cause)
	if !admitted || !r.admit(time.Now()) {
		return f, false
	}
	event := r.faultEvent(ctx, f, suppressed, 3)
	if r.client.CaptureEvent(event, nil, nil) == nil {
		return f, false
	}
	f.event = event
	return f, true
}

// exceptionWorthy is whether a failure is sent as an exception: not a cancellation, refusal, peer reset or expected cause.
func exceptionWorthy(f Fault, setup bool) bool {
	return f.Outcome != "canceled" && f.Outcome != "rejected" && !ObservedOnlyPeerReset(f) && !expectedFault(f, setup)
}

// faultEvent is f's event; skip counts the frames above the reported call site, as safeStack does from here. A
// recovery (outcome success) is an info event in its failure's group.
func (r *Reporter) faultEvent(ctx context.Context, f Fault, suppressed uint32, skip int) *sentry.Event {
	event := sentry.NewEvent()
	event.Level = sentry.LevelError
	event.Tags = map[string]string{"component": f.Component, "operation": f.Operation, "stage": f.Stage, "code": f.Code, "cause": f.Cause, "error_type": f.ErrorType, "support_reference": f.SupportReference}
	event.Tags["source_file"], event.Tags["source_function"], event.Tags["source_line"] = f.SourceFile, f.SourceFunction, strconv.Itoa(f.SourceLine)
	if f.ServiceComponent != "" {
		event.Tags["service_component"] = f.ServiceComponent
	}
	if f.ErrorMessage != "" {
		event.Tags["error_message"] = f.ErrorMessage
	}
	if f.ReadinessProbe != "" {
		event.Tags["readiness_probe"] = f.ReadinessProbe
	}
	if f.Errno != 0 {
		event.Tags["errno"] = strconv.Itoa(f.Errno)
	}
	if f.HTTPStatus >= 400 && f.HTTPStatus <= 599 {
		event.Tags["http_status"] = strconv.Itoa(f.HTTPStatus)
	}
	if len(f.ErrorChain) > 0 {
		event.Tags["error_chain"] = strings.Join(f.ErrorChain, ",")
	}
	event.Exception = []sentry.Exception{{Type: f.Code, Value: f.Cause, Stacktrace: eventStack(ctx, skip)}}
	event.Fingerprint = []string{"{{ default }}", f.Component, f.Stage, f.Code, f.Cause}
	if f.Outcome == "success" {
		event.Level, event.Tags["outcome"] = sentry.LevelInfo, recoveredOutcome
	}
	if suppressed > 0 {
		event.Tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	if span := sentry.SpanFromContext(ctx); span != nil {
		event.Contexts = map[string]sentry.Context{"trace": {"trace_id": span.TraceID, "span_id": span.SpanID}}
	}
	return event
}

// recoveredOutcome tags the event that ends a reported failure streak (Streak.Succeed).
const recoveredOutcome = "recovered"

// ObservedOnlyPeerReset reports whether f is a peer ending a private-access, peer-stream or tunnel stream with a
// reset or broken pipe. That is the network's doing, not a defect of ours, so it is logged and counted but never an exception (cloudflared
// ignoredErrors, Teleport utils/errors.go). Scoped to the peer-stream codes: a reset on a control-plane or local
// request has another code/operation and stays an exception, as does the intentional private_access_peer_* refusal.
func ObservedOnlyPeerReset(f Fault) bool {
	if !f.PeerResetOnly {
		return false
	}
	return f.Code == "private_access_reset" || f.Code == "native_private_failed" || f.Operation == "peer_stream"
}

// expectedFault reports whether f is an expected condition (reporting.ExpectedCause: a reset, a timeout, a failed
// lookup, a canceled request): logged and counted, never an exception. A setup failure (install, sign-in, pairing)
// is the user's to share and stays one whatever its cause.
func expectedFault(f Fault, setup bool) bool {
	return !setup && f.ExpectedOnly && reporting.ExpectedCause(f.Cause)
}

func faultStage(value string) string { return clientreport.Stage(value) }
func faultCode(value string) string  { return clientreport.Code(value) }

func validTypeChain(value string) bool {
	types := strings.Split(value, ",")
	if len(types) > 8 {
		return false
	}
	for _, name := range types {
		if !reporting.ValidErrorType(name) {
			return false
		}
	}
	return true
}
func validErrno(value string) bool {
	number, err := strconv.ParseUint(value, 10, 32)
	return err == nil && number != 0 && strconv.FormatUint(number, 10) == value
}

func validHTTPStatus(value string) bool {
	number, err := strconv.Atoi(value)
	return err == nil && number >= 400 && number <= 599 && strconv.Itoa(number) == value
}
