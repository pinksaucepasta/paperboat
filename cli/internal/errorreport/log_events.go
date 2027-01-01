package errorreport

// The CLI's side of the log bridge (shared/logging): an Error log record becomes one error event. A record's message
// and attributes may carry upstream URLs, names, credentials or payloads, so neither is exported: the event is its
// source line and, for an error attribute, the error's cause and type names and its text reduced to the programs' own
// wording (see reporting.LogEvent). The local diagnostic record is the log handler's own.

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const logCode = "error_log"

type logSink struct {
	reporter             *Reporter
	component, reference string
}

// LogSink reports a process's Error log records as component; reference is the process's own support reference,
// used when a record carries none. Every such event of one process then carries the same reference, so events from
// one process can be linked to each other (and to the reference that process printed); deploy/README's telemetry
// section says so.
func (r *Reporter) LogSink(component, reference string) reporting.LogSink {
	return logSink{reporter: r, component: Component(component), reference: reference}
}

func (s logSink) LogReporting() bool { return s.reporter.Enabled() }

// AdmitLine spends nothing: which lines are sent is known only once read.
func (s logSink) AdmitLine() bool { return s.reporter.Enabled() && s.reporter.logs }

// CaptureLine sends a warning that names its cause, without the error's words, within the logs budget. Errors are
// already sent as events.
func (s logSink) CaptureLine(line reporting.Line) {
	r := s.reporter
	cause := line.Fields["cause"]
	if line.Level != "warn" || cause == "" || cause == "context_canceled" || !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	if r.repeatedLine(strings.Join([]string{line.Message, cause, line.Fields["stage"], line.Fields["reason"]}, "|"), time.Now()) || !r.admitSignal(0) {
		return
	}
	delete(line.Fields, "error")
	line.Emit(r.context(context.Background()))
}

func (s logSink) CaptureLog(entry reporting.LogEvent) {
	r := s.reporter
	if !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	line := strconv.Itoa(entry.SourceLine)
	// suppressed includes what entry.Suppressed already counted.
	admitted, suppressed := r.flood.AdmitLog(s.component+"/"+logCode+"/"+reporting.LogSource(entry), entry.Suppressed)
	if !admitted {
		return
	}
	cause, errorType := entry.Projection.Cause, entry.Projection.ErrorType
	if !ValidCause(cause) {
		cause = "internal"
	}
	if !reporting.ValidErrorType(errorType) {
		errorType = "error"
	}
	reference := entry.SupportReference
	if !supportref.Valid(reference) {
		reference = s.reference
	}
	tags := map[string]string{"component": s.component, "operation": "diagnostic", "stage": "logging", "code": logCode, "cause": cause, "error_type": errorType}
	if supportref.Valid(reference) {
		tags["support_reference"] = reference
	}
	if file, function := entry.SourceFile, reporting.SafeSourceFunction(entry.SourceFunction); reporting.ValidSourceFile(file) && function != "" && entry.SourceLine > 0 {
		tags["source_file"], tags["source_function"], tags["source_line"] = file, function, line
	}
	if message := redact.ExportErrorText(entry.ErrorMessage); message != "" {
		tags["error_message"] = message
	}
	if chain := strings.Join(entry.Projection.ErrorChain, ","); chain != "" && validTypeChain(chain) {
		tags["error_chain"] = chain
	}
	if entry.Projection.Errno > 0 {
		tags["errno"] = strconv.Itoa(entry.Projection.Errno)
	}
	if status := entry.Projection.HTTPStatus; status >= 400 && status <= 599 {
		tags["http_status"] = strconv.Itoa(status)
	}
	if suppressed > 0 {
		tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	if entry.Warning {
		tags["log_level"] = "warning"
	}
	event := sentry.NewEvent()
	event.Level, event.Timestamp, event.Tags = sentry.LevelError, entry.At, tags
	event.Exception = []sentry.Exception{{Type: logCode, Value: cause}}
	ctx := context.Background()
	if tags["support_reference"] != "" {
		ctx = supportref.WithContext(ctx, tags["support_reference"])
	}
	r.client.CaptureEvent(event, &sentry.EventHint{Context: ctx}, nil)
}

// repeatedLine is whether the same line was sent within the last 30 s, as a repeated record is left out of the local log.
func (r *Reporter) repeatedLine(key string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if last, seen := r.sentLines[key]; seen && now.Sub(last) < 30*time.Second {
		return true
	}
	if r.sentLines == nil || len(r.sentLines) >= 512 {
		r.sentLines = map[string]time.Time{}
	}
	r.sentLines[key] = now
	return false
}
