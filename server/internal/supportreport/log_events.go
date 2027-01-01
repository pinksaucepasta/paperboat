package supportreport

// The server's side of the log bridge (shared/logging): an Error log record that no explicit capture reported
// becomes one Sentry event, with nothing of the record's text (see reporting.LogEvent). Nothing is stored: support
// references resolve through the explicit fault records.

import (
	"strconv"
	"strings"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/redact"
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

// CaptureLog implements reporting.LogSink, limited per source file and line under the log events' own hourly
// allowance, apart from captured faults.
func (s *Service) CaptureLog(entry reporting.LogEvent) {
	if !s.beginAdmission() {
		return
	}
	defer s.endAdmission()
	if s.client == nil {
		return
	}
	// suppressed includes what entry.Suppressed already counted.
	admitted, suppressed := s.flood.AdmitLog(logCode+"/"+reporting.LogSource(entry), entry.Suppressed)
	if !admitted {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	event := NewLogEvent(entry, suppressed)
	if event == nil {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	event.Release = s.release
	if s.client.CaptureEvent(event, nil, nil) == nil {
		s.sdkSubmissionsDropped.Add(1)
	}
}

// NewLogEvent is the error event of one log record, built as a fault event is; suppressed counts the records held
// back before it. The client's export boundary must be SanitizeFaultEvent or the service's own. It is nil for a
// record no event can be built from.
func NewLogEvent(entry reporting.LogEvent, suppressed uint32) *sentry.Event {
	fault := Fault{
		Component: "paperboat-server", Operation: "service_lifecycle", Stage: "service_error", Code: logCode,
		Cause: entry.Projection.Cause, ErrorType: safeErrorTypeValue(entry.Projection.ErrorType),
		SourceFile: reporting.SafeSourceFile(entry.SourceFile), SourceFunction: reporting.SafeSourceFunction(entry.SourceFunction), SourceLine: entry.SourceLine,
		SupportReference: entry.SupportReference, ErrorMessage: redact.ExportErrorText(entry.ErrorMessage), ErrorChain: entry.Projection.ErrorChain, Errno: entry.Projection.Errno,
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
	event := NewFaultEvent(fault, nil)
	if event == nil {
		return nil
	}
	// NewFaultEvent rebuilt the event from the fault alone; add what makes it a log event, and let the export
	// boundary filter it again.
	if entry.Warning {
		event.Tags["log_level"] = "warning"
	}
	if suppressed > 0 {
		event.Tags["suppressed_events"] = strconv.FormatUint(uint64(suppressed), 10)
	}
	reporting.FinishLogEvent(event, event)
	event.EventID, event.Timestamp = sentry.EventID(strings.ReplaceAll(uuid.NewString(), "-", "")), entry.At
	return event
}
