package reporting

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// Fault is a structured, privacy-safe projection of a service failure. Err
// values are classified by type, and their Error strings are emitted only as
// ErrorMessage reduces them.
type Fault struct {
	Schema    string    `json:"schema"`
	At        time.Time `json:"at"`
	Severity  string    `json:"severity"`
	Component string    `json:"component"`
	Operation string    `json:"operation"`
	Stage     string    `json:"stage"`
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	Cause     string    `json:"cause"`
	ErrorType string    `json:"error_type"`
	// ErrorMessage names the cause: the error's text as the function ErrorMessage reduces it.
	ErrorMessage     string   `json:"error_message,omitempty"`
	ErrorChain       []string `json:"error_chain,omitempty"`
	Outcome          string   `json:"outcome"`
	SupportReference string   `json:"support_reference"`
	CorrelationID    string   `json:"correlation_id"`
	expectedOnly     bool     // every terminal branch has an expected cause (Projection.ExpectedOnly)
	Errno            int      `json:"errno,omitempty"`
	HTTPStatus       int      `json:"http_status,omitempty"`
	// Path is the control API path a failed request used (a fixed route, never an id or query).
	Path string `json:"path,omitempty"`
	// Responder and ResponseBody say who answered a refused control request and a short filtered excerpt of it.
	Responder      string `json:"responder,omitempty"`
	ResponseBody   string `json:"response_body,omitempty"`
	SourceFile     string `json:"source_file,omitempty"`
	SourceFunction string `json:"source_function,omitempty"`
	SourceLine     int    `json:"source_line,omitempty"`
	// StreakFailures and StreakSeconds describe a streak that ended (RecoverStreak): its failures and how long it lasted.
	StreakFailures uint64 `json:"streak_failures,omitempty"`
	StreakSeconds  int64  `json:"streak_seconds,omitempty"`
}

// Definition is one named failure a service reports: where it happened and the bounded labels it carries.
// Name may contain %s, replaced by the service name (relay, tunnel) of the reporting component.
type Definition struct {
	Operation string
	Stage     string
	Name      string
	Code      string
	Outcome   string
}

var failureDefinitions = map[string]Definition{
	"control_request": {Operation: "dependency_health", Stage: "control_request", Name: "%s_control_request_failed", Code: "control_request_failed"},
	"service_config":  {Operation: "service_lifecycle", Stage: "configure", Name: "%s_service_setup_failed", Code: "service_setup_failed", Outcome: "rejected"},
	"service_build":   {Operation: "service_lifecycle", Stage: "configure", Name: "%s_service_setup_failed", Code: "service_setup_failed"},
	"service_start":   {Operation: "service_lifecycle", Stage: "startup", Name: "%s_service_start_failed", Code: "service_start_failed"},
	"service_run":     {Operation: "service_lifecycle", Stage: "serve", Name: "%s_service_failed", Code: "service_failed"},
	"report_test":     {Operation: "service_lifecycle", Stage: "report_test", Name: "%s_report_test", Code: "report_test"},
	"process_panic":   {Operation: "service_lifecycle", Stage: "process", Name: "%s_process_panicked", Code: "process_panic"},
	"http_5xx":        {Operation: "service_lifecycle", Stage: "http_request", Name: "%s_http_request_failed", Code: "http_server_error"},
}

// PanicFailure classifies a recovered panic without retaining its value.
type PanicFailure struct{}

func (PanicFailure) Error() string { return "process panicked" }

type supportReferenceContextKey struct{}

func WithSupportReference(ctx context.Context, reference string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validReference(reference) {
		return ctx
	}
	return context.WithValue(ctx, supportReferenceContextKey{}, reference)
}

func SupportReference(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	reference, _ := ctx.Value(supportReferenceContextKey{}).(string)
	if validReference(reference) {
		return reference
	}
	return ""
}

// CaptureFailure writes one local structured event even when Sentry is
// disabled or unreachable. The same generated/caller reference is used by the
// local event and Sentry envelope. Unknown definition keys collapse to a
// producer-owned safe bucket.
func (r *Reporter) CaptureFailure(ctx context.Context, definition string, err error) Fault {
	return r.observeFailure(ctx, definition, err, true, "")
}

// ObserveFailure records a recoverable attempt locally and as structured SDK
// telemetry. The final service owner alone decides whether to capture an exception.
func (r *Reporter) ObserveFailure(ctx context.Context, definition string, err error) Fault {
	return r.observeFailure(ctx, definition, err, false, "")
}

// FailStreak reports a failure that repeats until it recovers (a loop's retries, a dependency every request needs):
// every failure is observed, and the streak's report (Streaks.Fail) is captured as an exception whatever its cause,
// since a dependency of ours that keeps failing is ours to fix even when the network is the cause. A canceled or
// refused attempt is only observed and does not count. key names the streak within definition.
func (r *Reporter) FailStreak(ctx context.Context, key, definition string, err error) Fault {
	return r.observeFailure(ctx, definition, err, true, definition+"/"+key)
}

// ControlFailure is FailStreak for a failed control-plane request: one streak per call (its fixed API path or name),
// which a success of the same call ends (ControlRecovered).
func (r *Reporter) ControlFailure(ctx context.Context, call, reference string, err error) {
	r.observeFailure(WithSupportReference(ctx, reference), "control_request", err, true, "control_request/"+call)
}

// ControlRecovered ends call's control request streak (RecoverStreak).
func (r *Reporter) ControlRecovered(call string) { r.RecoverStreak(call, "control_request") }

// RecoverStreak ends key's streak with one local info record of how many failures it held and for how long, and,
// when the streak's failure was sent, one info event grouped with it. It costs one atomic load when nothing is failing.
func (r *Reporter) RecoverStreak(key, definition string) {
	if r == nil || !r.streaks.Failing() {
		return
	}
	end := r.streaks.Recover(definition + "/" + key)
	if end.Failures == 0 {
		return
	}
	d, ok := failureDefinitions[definition]
	if !ok {
		d = Definition{Operation: "service_lifecycle", Stage: "unknown", Name: "%s_failure", Code: "internal_failure"}
	}
	component := "paperboat-relay"
	if components[r.component] {
		component = r.component
	}
	fault := Fault{
		Schema: "paperboat.edge_event.v1", At: time.Now().UTC(), Severity: "info", Component: component,
		Operation: d.Operation, Stage: d.Stage, Name: serviceName(component, d.Name) + "_recovered", Code: d.Code,
		Cause: "none", ErrorType: "none", Outcome: "success",
		StreakFailures: end.Failures, StreakSeconds: int64(time.Since(end.Since) / time.Second),
	}
	if r.localFault != nil {
		r.localFault(fault)
	} else {
		writeLocalFault(fault)
	}
	if sent, ok := end.First.(sentFailure); ok && end.Sent {
		r.captureRecovery(sent)
	}
}

// sentFailure is a streak's failure event as it was sent, kept for its recovery (StreakFailure.Keep).
type sentFailure struct {
	flood string
	event *sentry.Event
}

// captureRecovery sends the end of a streak as its failure's event again at info level with outcome success: the same
// exception and stack, so it lands in the failure's issue. It has its own flood key, so it never uses the failure's.
func (r *Reporter) captureRecovery(failure sentFailure) {
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	if admitted, _ := r.flood.Admit(failure.flood + "/recovered"); !admitted {
		r.droppedErrors.Add(1)
		return
	}
	if !r.permit(&r.sent, &r.droppedErrors, maxEvents) {
		return
	}
	event := *failure.event
	event.EventID, event.Timestamp, event.Level = "", time.Time{}, sentry.LevelInfo
	event.Tags = maps.Clone(failure.event.Tags)
	event.Tags["outcome"] = "success"
	delete(event.Tags, "suppressed_events")
	r.client.CaptureEvent(&event, nil, nil)
}

// ExpectedCause reports whether cause is the network's or a caller's doing (a reset, a timeout, a lookup that failed,
// a canceled request), not a defect of ours. A fault is gated only when every terminal branch of its error has such a
// cause (Projection.ExpectedOnly): a framing bug joined with a reset is still ours. Such failures are logged and counted, never sent as exceptions
// (cloudflared ignoredErrors, Teleport IsOKNetworkError); a bug of ours stays cause "internal".
func ExpectedCause(cause string) bool {
	switch cause {
	case "connection_reset", "broken_pipe", "connection_closed", "end_of_stream", "truncated_stream", "network_unreachable", "network_timeout", "dns_failure", "connection_refused", "deadline_exceeded", "context_canceled":
		return true
	}
	return false
}

// observeFailure records err and, when capture is set, may send it as an exception. A non-empty streak key captures
// only the streak's report (Streaks.Fail), and then whatever its cause.
func (r *Reporter) observeFailure(ctx context.Context, definition string, err error, capture bool, streakKey string) Fault {
	if err == nil {
		return Fault{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// A request's failure reported here is not reported again by its HTTP wrapper (shared/httpaccess).
	httpaccess.MarkReported(ctx)
	d, ok := failureDefinitions[definition]
	if !ok {
		d = Definition{Operation: "service_lifecycle", Stage: "unknown", Name: "%s_failure", Code: "internal_failure"}
	}
	reference := SupportReference(ctx)
	if reference == "" {
		reference = requestReference(err)
	}
	if reference == "" {
		reference = Reference()
	}
	if reference == "" {
		return Fault{}
	}
	component := "paperboat-relay"
	if r != nil && components[r.component] {
		component = r.component
	}
	fault := projectFault(component, d, reference, err)
	fault.SupportReference = reference
	fault.CorrelationID = reference
	if pc, file, line, ok := runtime.Caller(2); ok {
		fault.SourceFile = SafeSourceFile(file)
		fault.SourceLine = line
		if function := runtime.FuncForPC(pc); function != nil {
			fault.SourceFunction = safeSourceFunction(function.Name())
		}
	}
	streakReport := false
	var streak StreakFailure
	if streakKey != "" && capture {
		// Counted before the submit check: a disabled reporter still ends and restarts streaks the same way.
		if r != nil && fault.Outcome == "failed" {
			streaks := &r.streaks
			if definition == "http_5xx" || definition == "error_page" {
				// A wrapper sees no success, so these keys end only by a quiet spell: kept apart, they never make
				// RecoverStreak's success path take the lock.
				streaks = &r.httpStreaks
			}
			streak = streaks.Fail(streakKey, "", fault.expectedOnly && ExpectedCause(fault.Cause), true)
			streakReport = streak.Raise
		}
		capture = streakReport
	}
	if r != nil && r.localFault != nil {
		r.localFault(fault)
	} else {
		writeLocalFault(fault)
	}
	if !r.beginSubmit() {
		return fault
	}
	defer r.fence.End()
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	r.captureFaultLog(ctx, fault)
	if r.metrics && r.permit(&r.metricsSent, &r.droppedMetrics, maxDetailMetrics) {
		meter := sentry.NewMeter(ctx)
		meter.SetAttributes(attribute.String("component", r.component), attribute.String("operation", fault.Operation), attribute.String("outcome", fault.Outcome), attribute.String("code", fault.Code))
		meter.Count("paperboat.operation.count", 1)
	}
	// Startup and build failures are the tracker's whatever their cause: a service that cannot reach its database at
	// boot is a setup failure, not a network blip.
	setup := definition == "service_start" || definition == "service_build"
	if !capture || fault.Outcome == "canceled" || fault.Outcome == "rejected" || fault.expectedOnly && ExpectedCause(fault.Cause) && !setup && !streakReport {
		return fault
	}
	flood := fault.Component + "/" + fault.Stage + "/" + fault.Code + "/" + fault.Cause
	if definition == "error_page" {
		// Each page path is its own failure: another path's bucket must not silence it (the hourly cap still holds).
		flood += "/" + streakKey
	}
	admitted, suppressed := r.flood.Admit(flood)
	if !admitted {
		r.droppedErrors.Add(1)
		return fault
	}
	if !r.permit(&r.sent, &r.droppedErrors, maxEvents) {
		return fault
	}
	event := &sentry.Event{
		Level: sentry.LevelError, Message: "paperboat service failure",
		Tags: map[string]string{
			"operation": fault.Operation, "stage": fault.Stage, "name": fault.Name,
			"code": fault.Code, "cause": fault.Cause, "error_type": fault.ErrorType,
			"outcome": fault.Outcome, "support_reference": fault.SupportReference,
		},
		Exception:   []sentry.Exception{{Type: fault.Code, Value: fault.Cause, Stacktrace: stack(2)}},
		Fingerprint: []string{"{{ default }}", fault.Component, fault.Stage, fault.Code, fault.Cause},
	}
	addFaultTags(event.Tags, fault)
	if suppressed > 0 {
		event.Tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	if r.client.CaptureEvent(event, nil, nil) != nil {
		streak.Keep(sentFailure{flood: flood, event: event}, true)
	}
	return fault
}

func (r *Reporter) captureFaultLog(ctx context.Context, fault Fault) {
	if r == nil || !r.enabled || r.hub == nil || !r.logs || !r.permit(&r.logsSent, &r.droppedLogs, maxLogs) {
		return
	}
	ctx = sentry.SetHubOnContext(ctx, r.hub)
	logger := sentry.NewLogger(ctx)
	entry := logger.Error()
	if fault.Severity == "info" {
		entry = logger.Info()
	}
	attrs := []attribute.Builder{
		attribute.String("component", fault.Component), attribute.String("operation", fault.Operation),
		attribute.String("stage", fault.Stage), attribute.String("name", fault.Name),
		attribute.String("outcome", fault.Outcome), attribute.String("code", fault.Code),
		attribute.String("cause", fault.Cause), attribute.String("error_type", fault.ErrorType),
		attribute.String("support_reference", fault.SupportReference), attribute.String("correlation_id", fault.CorrelationID),
		attribute.String("error_chain", strings.Join(fault.ErrorChain, ",")),
	}
	if fault.ErrorMessage != "" {
		attrs = append(attrs, attribute.String("error_message", fault.ErrorMessage))
	}
	if fault.Errno > 0 {
		attrs = append(attrs, attribute.String("errno", strconv.Itoa(fault.Errno)))
	}
	if fault.HTTPStatus >= http.StatusBadRequest && fault.HTTPStatus <= 599 {
		attrs = append(attrs, attribute.String("http_status", strconv.Itoa(fault.HTTPStatus)))
	}
	if fault.SourceFile != "" {
		attrs = append(attrs, attribute.String("source_file", fault.SourceFile))
	}
	if fault.SourceFunction != "" {
		attrs = append(attrs, attribute.String("source_function", fault.SourceFunction))
	}
	if fault.SourceLine > 0 {
		attrs = append(attrs, attribute.String("source_line", strconv.Itoa(fault.SourceLine)))
	}
	if fault.Path != "" {
		attrs = append(attrs, attribute.String("path", fault.Path))
	}
	if fault.Responder != "" || fault.ResponseBody != "" {
		attrs = append(attrs, attribute.String("responder", fault.Responder), attribute.String("response_body", fault.ResponseBody))
	}
	logger.SetAttributes(attrs...)
	if fault.Severity == "warning" {
		entry = logger.Warn()
	}
	entry.Emit("paperboat.operation")
}

func projectFault(component string, definition Definition, reference string, err error) Fault {
	fault := Fault{
		Schema: "paperboat.edge_event.v1", At: time.Now().UTC(), Severity: "error",
		Component: component, Operation: definition.Operation, Stage: definition.Stage,
		Name: serviceName(component, definition.Name), Code: definition.Code, Cause: "internal", ErrorType: "error",
		Outcome: "failed", SupportReference: reference, CorrelationID: reference,
	}
	// Project's walk is bounded (an error chain may cycle); it also finds the request path.
	var located interface{ DiagnosticPath() string }
	var answered interface{ DiagnosticResponse() (string, string) }
	p := Project(err, Options{Visit: func(node error) {
		if located == nil {
			located, _ = node.(interface{ DiagnosticPath() string })
		}
		if answered == nil {
			answered, _ = node.(interface{ DiagnosticResponse() (string, string) })
		}
	}})
	if answered != nil {
		fault.Responder, fault.ResponseBody = answered.DiagnosticResponse()
	}
	fault.Cause, fault.ErrorType, fault.ErrorChain, fault.Errno, fault.HTTPStatus = p.Cause, p.ErrorType, p.ErrorChain, p.Errno, p.HTTPStatus
	fault.expectedOnly = p.ExpectedOnly
	fault.ErrorMessage = ErrorMessage(err)
	if located != nil && safeRoutePath(located.DiagnosticPath()) {
		fault.Path = located.DiagnosticPath()
	}
	if definition.Outcome != "" {
		fault.Outcome = definition.Outcome
		if definition.Outcome == "rejected" {
			fault.Severity = "warning"
		}
	}
	if fault.Cause == "context_canceled" {
		fault.Outcome, fault.Severity = "canceled", "info"
	} else if p.Rejected {
		fault.Outcome, fault.Severity = "rejected", "warning"
	}
	return fault
}

// SafeErrorMetadata returns bounded enum/type metadata for a wrapped error; it never evaluates Error.
func SafeErrorMetadata(err error) (cause, errorType string) {
	p := Project(err, Options{})
	return p.Cause, p.ErrorType
}

// SafeFailureDetails returns bounded enum/type/status metadata for user-facing diagnostics.
func SafeFailureDetails(err error) (cause, errorType string, httpStatus int) {
	p := Project(err, Options{})
	return p.Cause, p.ErrorType, p.HTTPStatus
}

// SafeFailureCause projects a bounded cause enum for console diagnostics.
func SafeFailureCause(err error) string {
	return Project(err, Options{}).Cause
}

func safeErrorType(typ reflect.Type) string {
	if typ == nil {
		return "error"
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	name := typ.Name()
	if name == "" || len(name) > 64 {
		return "error"
	}
	for _, character := range name {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_') {
			return "error"
		}
	}
	return name
}

func sameError(err, target error) bool {
	if err == nil || target == nil {
		return false
	}
	typ := reflect.TypeOf(err)
	return typ.Comparable() && typ == reflect.TypeOf(target) && err == target
}

func validStage(stage string) bool {
	_, ok := stageNames[stage]
	return ok
}

func failureName(component, stage string) string {
	name, ok := stageNames[stage]
	if !ok {
		name = stageNames["unknown"]
	}
	return serviceName(component, name)
}

func validCause(cause string) bool { return causes[cause] }

// ValidService is whether the words are among those a relay or an edge uses for a failure.
func ValidService(operation, stage, code, cause string) bool {
	return operations[operation] && validStage(stage) && codes[code] && validCause(cause)
}

func validErrorType(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_') {
			return false
		}
	}
	return true
}

func validTypeChain(value string) bool {
	if value == "" {
		return false
	}
	types := strings.Split(value, ",")
	if len(types) > 8 {
		return false
	}
	for _, name := range types {
		if !validErrorType(name) {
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

func safeSourceFunction(value string) string {
	if slash := strings.LastIndexByte(value, '/'); slash >= 0 {
		value = value[slash+1:]
	}
	value = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' {
			return r
		}
		return -1
	}, value)
	if len(value) > 64 {
		value = value[:64]
	}
	return value
}

func validSourceFunction(value string) bool {
	return value != "" && len(value) <= 64 && safeSourceFunction(value) == value
}

const (
	repoModulePrefix = "github.com/pinksaucepasta/paperboat/"
	maxSourceFile    = 128
)

// SafeSourceFile keeps a -trimpath source path without exposing a local machine path.
// Paths in this repository lose the module prefix ("server/internal/httpapi/errors.go"); other
// relative module paths are kept (with any @version suffix dropped). An absolute path, a path
// with traversal ("..") or empty/dot segments, a path longer than maxSourceFile, or anything
// outside safe characters falls back to the sanitized base name.
func SafeSourceFile(value string) string {
	if value == "" {
		return ""
	}
	value = strings.ReplaceAll(value, "\\", "/")
	if strings.HasPrefix(value, "/") || hasDrivePrefix(value) {
		return safeFileBase(value)
	}
	value = strings.TrimPrefix(value, repoModulePrefix)
	segments := strings.Split(value, "/")
	clean := make([]string, 0, len(segments))
	for _, seg := range segments {
		if at := strings.IndexByte(seg, '@'); at >= 0 {
			seg = seg[:at]
		}
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") || !safeSourceSegment(seg) {
			return safeFileBase(value)
		}
		clean = append(clean, seg)
	}
	out := strings.Join(clean, "/")
	if len(out) > maxSourceFile {
		return safeFileBase(value)
	}
	return out
}

// ValidSourceFile reports whether value is non-empty, canonical and accepted by SafeSourceFile.
func ValidSourceFile(value string) bool {
	return value != "" && SafeSourceFile(value) == value
}

func hasDrivePrefix(value string) bool {
	return len(value) >= 2 && (value[0] >= 'a' && value[0] <= 'z' || value[0] >= 'A' && value[0] <= 'Z') && value[1] == ':'
}

func isSourceFileChar(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.'
}

func safeSourceSegment(seg string) bool {
	for _, r := range seg {
		if !isSourceFileChar(r) {
			return false
		}
	}
	return true
}

func safeFileBase(value string) string {
	if hasDrivePrefix(value) {
		value = value[2:]
	}
	if strings.HasSuffix(value, "/") {
		return ""
	}
	base := path.Base(value)
	if base == "" || base == "." || base == ".." || base == "/" || strings.Contains(base, "..") {
		return ""
	}
	var out strings.Builder
	for _, r := range base {
		if isSourceFileChar(r) {
			out.WriteRune(r)
		}
		if out.Len() >= maxSourceFile {
			break
		}
	}
	return out.String()
}

func addFaultTags(tags map[string]string, fault Fault) {
	tags["correlation_id"] = fault.CorrelationID
	if fault.ErrorMessage != "" {
		tags["error_message"] = fault.ErrorMessage
	}
	if len(fault.ErrorChain) > 0 {
		tags["error_chain"] = strings.Join(fault.ErrorChain, ",")
	}
	if fault.Errno > 0 {
		tags["errno"] = strconv.Itoa(fault.Errno)
	}
	if fault.HTTPStatus >= http.StatusBadRequest && fault.HTTPStatus <= 599 {
		tags["http_status"] = strconv.Itoa(fault.HTTPStatus)
	}
	if fault.SourceFile != "" {
		tags["source_file"] = fault.SourceFile
	}
	if fault.SourceFunction != "" {
		tags["source_function"] = fault.SourceFunction
	}
	if fault.SourceLine > 0 {
		tags["source_line"] = strconv.Itoa(fault.SourceLine)
	}
}

// safeRoutePath admits only a fixed API route: lower-case words, no query; prefixed ids (route_…) are refused.
func safeRoutePath(path string) bool {
	if len(path) > 96 || !strings.HasPrefix(path, "/v1/") {
		return false
	}
	for _, r := range path {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '/' && r != '-' {
			return false
		}
	}
	return true
}

func writeLocalFault(fault Fault) {
	// The destination is os.Stderr at the time of the fault, not at the first fault of the process.
	localLogger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{ReplaceAttr: func(_ []string, value slog.Attr) slog.Attr {
		if value.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return value
	}}))
	level := slog.LevelError
	if fault.Severity == "info" {
		level = slog.LevelInfo
	} else if fault.Severity == "warning" {
		level = slog.LevelWarn
	}
	attrs := []slog.Attr{
		slog.String("schema", fault.Schema), slog.Time("at", fault.At),
		slog.String("severity", fault.Severity), slog.String("component", fault.Component),
		slog.String("operation", fault.Operation), slog.String("stage", fault.Stage),
		slog.String("name", fault.Name), slog.String("code", fault.Code),
		slog.String("cause", fault.Cause), slog.String("error_type", fault.ErrorType),
		slog.Any("error_chain", fault.ErrorChain), slog.String("outcome", fault.Outcome),
		slog.String("support_reference", fault.SupportReference), slog.String("correlation_id", fault.CorrelationID),
	}
	if fault.ErrorMessage != "" {
		attrs = append(attrs, slog.String("error_message", fault.ErrorMessage))
	}
	if fault.Errno > 0 {
		attrs = append(attrs, slog.Int("errno", fault.Errno))
	}
	if fault.HTTPStatus >= http.StatusBadRequest && fault.HTTPStatus <= 599 {
		attrs = append(attrs, slog.Int("http_status", fault.HTTPStatus))
	}
	if fault.SourceFile != "" {
		attrs = append(attrs, slog.String("source_file", fault.SourceFile))
	}
	if fault.SourceFunction != "" {
		attrs = append(attrs, slog.String("source_function", fault.SourceFunction))
	}
	if fault.SourceLine > 0 {
		attrs = append(attrs, slog.Int("source_line", fault.SourceLine))
	}
	if fault.Path != "" {
		attrs = append(attrs, slog.String("path", fault.Path))
	}
	if fault.Responder != "" || fault.ResponseBody != "" {
		attrs = append(attrs, slog.String("responder", fault.Responder), slog.String("response_body", fault.ResponseBody))
	}
	if fault.StreakFailures > 0 {
		attrs = append(attrs, slog.Uint64("streak_failures", fault.StreakFailures), slog.Int64("streak_seconds", fault.StreakSeconds))
	}
	localLogger.LogAttrs(context.Background(), level, fault.Name, attrs...)
}

func (PanicFailure) processPanic() {}
