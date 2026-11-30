package supportreport

// The server's side of the log bridge (shared/logging): an Error log record that no explicit capture reported
// becomes one Sentry event. Nothing is stored: support references resolve through the explicit fault records.

import (
	"strconv"
	"strings"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

const logCode = "error_log"

// ClassifyLogError names the server's own error causes (PostgreSQL states, TLS and DNS detail) for a log record's
// error, as ProjectFault does.
var ClassifyLogError reporting.NodeClassifier = serverCause

// LogReporting implements reporting.LogSink.
func (s *Service) LogReporting() bool {
	return s != nil && s.client != nil && !s.closed.Load()
}

// CaptureLog implements reporting.LogSink, under the same repeated-fault and hourly limits as captured faults.
func (s *Service) CaptureLog(entry reporting.LogEvent) {
	if !s.beginAdmission() {
		return
	}
	defer s.endAdmission()
	if s.client == nil {
		return
	}
	message := reporting.SafeLogMessage(entry.Message)
	fault := Fault{
		Component: "paperboat-server", Operation: "service_lifecycle", Stage: "service_error", Code: logCode,
		Cause: entry.Projection.Cause, ErrorType: safeErrorTypeValue(entry.Projection.ErrorType),
		SourceFile: safeSourceFile(entry.SourceFile), SourceFunction: reporting.SafeSourceFunction(entry.SourceFunction), SourceLine: entry.SourceLine,
		SupportReference: entry.SupportReference, ErrorChain: entry.Projection.ErrorChain, Errno: entry.Projection.Errno,
		HTTPStatus: boundedHTTPStatus(entry.Projection.HTTPStatus), Outcome: "failed", Severity: "error",
	}
	if !knownCause(fault.Cause) {
		fault.Cause = "internal"
	}
	if fault.ErrorType == "" {
		fault.ErrorType = "error"
	}
	if fault.Errno < 0 || fault.Errno > 65535 {
		fault.Errno = 0
	}
	if fault.SourceLine < 0 || fault.SourceLine > 1_000_000 {
		fault.SourceLine = 0
	}
	if !ValidReference(fault.SupportReference) {
		fault.SupportReference = NewReference()
	}
	if entry.Warning {
		fault.Severity = "warning"
	}
	admitted, suppressed := s.flood.Admit(logCode + "/" + fault.SourceFile + ":" + strconv.Itoa(fault.SourceLine) + "/" + message)
	if !admitted {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	event := NewFaultEvent(fault, nil)
	if event == nil {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	// NewFaultEvent rebuilt the event from the fault alone; add what makes it a log event, and let the export
	// boundary (BeforeSend, sanitize) filter it again.
	event.Tags["log_message"] = message
	if entry.Warning {
		event.Tags["log_level"] = "warning"
	}
	if total := entry.Suppressed + uint64(suppressed); total > 0 {
		event.Tags["suppressed_events"] = strconv.FormatUint(min(total, uint64(1<<32-1)), 10)
	}
	reporting.FinishLogEvent(event, event)
	event.EventID, event.Timestamp, event.Release = sentry.EventID(strings.ReplaceAll(uuid.NewString(), "-", "")), entry.At, s.release
	if s.client.CaptureEvent(event, nil, nil) == nil {
		s.sdkSubmissionsDropped.Add(1)
	}
}
