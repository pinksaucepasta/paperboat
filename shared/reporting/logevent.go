package reporting

// Error log records as events. shared/logging turns an Error record (or a Warn record that asks for it) into a
// LogEvent and hands it to the component's reporter, so a failure that is only logged still reaches Sentry.
//
// A LogEvent carries no text of the record: not its message, which a program may format with names, addresses or
// tokens, and no attribute value. An event is where it was logged (file, function, line), what the record's error
// attribute says through its Projection (cause and type names) and through ErrorMessage (its text reduced by
// redact.ErrorText: IP addresses and the programs' own wording), and a well formed support reference. Its title and grouping are built from all but ErrorMessage at the
// export boundary (FinishLogEvent).

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/redact"
)

const (
	logCode  = "error_log"
	logStage = "log"
)

// LogEvent is the content-free reading of one log record.
type LogEvent struct {
	At time.Time
	// Warning marks a record below Error that asked to be reported.
	Warning          bool
	SupportReference string
	SourceFile       string
	SourceFunction   string
	SourceLine       int
	// Projection reads the record's first error attribute; it is {Cause: "internal", ErrorType: "error"} without one.
	Projection Projection
	// ErrorMessage is that error's text as ErrorMessage gives it.
	ErrorMessage string
	// Suppressed counts records held back (repeated, over the limit or dropped from a full queue) before this one.
	Suppressed uint64
}

// LogSource is what log events are limited by: the source file and line that logged them.
func LogSource(entry LogEvent) string {
	return entry.SourceFile + ":" + strconv.Itoa(entry.SourceLine)
}

// LogTitle is a log event's title, from labels the export boundary has validated.
func LogTitle(file, function, line, cause, errorType string) string {
	source := "unknown source"
	if file != "" && function != "" && line != "" {
		source = file + ":" + line + " " + function
	}
	return source + ": " + cause + " (" + errorType + ")"
}

// LogSink receives the log records that become events.
type LogSink interface {
	// LogReporting is false when reporting is disabled or closed; the record is then not read at all.
	LogReporting() bool
	// CaptureLog sends one event. It is called from one background goroutine, never from the logging caller.
	CaptureLog(LogEvent)
}

type reportedContextKey struct{}

// MarkReported marks ctx for the log record of a failure the code already reported explicitly: passing it to the
// logger keeps shared/logging from sending the same failure a second time. It changes nothing in the log output.
func MarkReported(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, reportedContextKey{}, true)
}

// Reported reports whether ctx came from MarkReported.
func Reported(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	reported, _ := ctx.Value(reportedContextKey{}).(bool)
	return reported
}

// ValidReference reports whether value is a well formed support reference.
func ValidReference(value string) bool { return validReference(value) }

// LogReporting implements LogSink.
func (r *Reporter) LogReporting() bool {
	return r != nil && r.enabled && r.client != nil && !r.fence.Closed()
}

// CaptureLog implements LogSink: one error event. Log events have their own hourly and per-minute allowances, apart
// from explicit failure reports, and are limited per source file and line.
func (r *Reporter) CaptureLog(entry LogEvent) {
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	line := strconv.Itoa(entry.SourceLine)
	// suppressed includes what entry.Suppressed already counted.
	admitted, suppressed := r.flood.AdmitLog(r.component+"/"+logCode+"/"+LogSource(entry), entry.Suppressed)
	if !admitted {
		r.droppedErrors.Add(1)
		return
	}
	if !r.permit(&r.logEventsSent, &r.droppedErrors, maxLogEvents) {
		return
	}
	reference := entry.SupportReference
	if !validReference(reference) {
		reference = Reference()
	}
	cause, errorType := entry.Projection.Cause, entry.Projection.ErrorType
	if !validCause(cause) {
		cause = "internal"
	}
	if !validErrorType(errorType) {
		errorType = "error"
	}
	tags := map[string]string{
		"operation": "service_lifecycle", "stage": logStage, "code": logCode, "cause": cause, "error_type": errorType,
		"outcome": "failed", "support_reference": reference, "correlation_id": reference,
	}
	if entry.Warning {
		tags["log_level"] = "warning"
	}
	if message := redact.ExportErrorText(entry.ErrorMessage); message != "" {
		tags["error_message"] = message
	}
	if chain := strings.Join(entry.Projection.ErrorChain, ","); validTypeChain(chain) {
		tags["error_chain"] = chain
	}
	if errno := entry.Projection.Errno; errno > 0 {
		tags["errno"] = strconv.Itoa(errno)
	}
	if status := entry.Projection.HTTPStatus; status >= 400 && status <= 599 {
		tags["http_status"] = strconv.Itoa(status)
	}
	if file, function := safeSourceFile(entry.SourceFile), safeSourceFunction(entry.SourceFunction); file != "" && function != "" && entry.SourceLine > 0 {
		tags["source_file"], tags["source_function"], tags["source_line"] = file, function, line
	}
	if suppressed > 0 {
		tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	r.client.CaptureEvent(&sentry.Event{
		Level: sentry.LevelError, Timestamp: entry.At, Tags: tags,
		Exception: []sentry.Exception{{Type: logCode, Value: cause}},
	}, nil, nil)
}

// FinishLogEvent restores what a log event adds to the sanitized fault event: its title, its level, and grouping by
// source file, function, line, cause and error type (a fault groups by its classification instead). clean must hold
// the validated component, cause, error type and source tags; nothing else of event's text is used.
func FinishLogEvent(clean, event *sentry.Event) {
	file, function, line := clean.Tags["source_file"], clean.Tags["source_function"], clean.Tags["source_line"]
	cause, errorType := clean.Tags["cause"], clean.Tags["error_type"]
	title := LogTitle(file, function, line, cause, errorType)
	clean.Message = title
	if event.Tags["log_level"] == "warning" {
		clean.Level = sentry.LevelWarning
		clean.Tags["log_level"] = "warning"
	}
	if suppressed := event.Tags["suppressed_events"]; validErrno(suppressed) {
		clean.Tags["suppressed_events"] = suppressed
	}
	clean.Exception = []sentry.Exception{{Type: logCode, Value: title}}
	clean.Fingerprint = []string{"paperboat-error-log", clean.Tags["component"], file, function, line, cause, errorType}
}
