package errorreport

// The CLI's side of the log bridge (shared/logging): an Error log record becomes one error event. A CLI or daemon
// record's message and attributes may carry upstream URLs, credentials or payloads, so neither is exported: the event
// is its source line and, for an error attribute, the error's cause and type names. The local diagnostic record is the
// log handler's own.

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const logCode = "error_log"

type logSink struct {
	reporter             *Reporter
	component, reference string
}

// LogSink reports a process's Error log records as component; reference is the process's own support reference,
// used when a record carries none.
func (r *Reporter) LogSink(component, reference string) reporting.LogSink {
	return logSink{reporter: r, component: Component(component), reference: reference}
}

func (s logSink) LogReporting() bool { return s.reporter.Enabled() }

func (s logSink) CaptureLog(entry reporting.LogEvent) {
	r := s.reporter
	if !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	line := strconv.Itoa(entry.SourceLine)
	admitted, suppressed := r.flood.Admit(s.component + "/" + logCode + "/" + entry.SourceFile + ":" + line)
	if !admitted || !r.admit(time.Now()) {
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
	if file, function := entry.SourceFile, reporting.SafeSourceFunction(entry.SourceFunction); validSourceFile(file) && function != "" && entry.SourceLine > 0 {
		tags["source_file"], tags["source_function"], tags["source_line"] = file, function, line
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
	if total := entry.Suppressed + uint64(suppressed); total > 0 {
		tags["suppressed_events"] = strconv.FormatUint(min(total, uint64(1<<32-1)), 10)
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
