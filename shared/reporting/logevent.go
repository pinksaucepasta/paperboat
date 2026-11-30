package reporting

// Error log records as events. shared/logging turns an Error record (or a Warn record that asks for it) into a
// LogEvent and hands it to the component's reporter, so a failure that is only logged still reaches Sentry.
//
// A LogEvent follows the reporter's own privacy rules: no attribute value and no error text is ever exported. An
// error attribute contributes only its Projection (cause and type names), a support reference only when it is
// well formed, and the record's message only what SafeLogMessage keeps of it.

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
)

const (
	logCode  = "error_log"
	logStage = "log"

	maxLogMessageInput = 512
	maxLogMessage      = 160
	maxLogWord         = 64
	maxLogWordSegment  = 20
	redactedWord       = "[redacted]"
)

// LogEvent is the content-free reading of one log record.
type LogEvent struct {
	At time.Time
	// Warning marks a record below Error that asked to be reported.
	Warning bool
	// Message is SafeLogMessage of the record's message; sinks apply it again.
	Message          string
	SupportReference string
	SourceFile       string
	SourceFunction   string
	SourceLine       int
	// Projection reads the record's first error attribute; it is {Cause: "internal", ErrorType: "error"} without one.
	Projection Projection
	// Suppressed counts records held back (repeated, over the limit or dropped from a full queue) before this one.
	Suppressed uint64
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

// SafeLogMessage reduces a log message to its plain words: a message is written by the program, but a formatted one
// may carry data. A word is kept only when it is made of letters (with _ - ' joining short parts) or is a number of
// at most three digits, such as an HTTP status. Anything else — an address, email, URL, DSN, path, host name,
// key=value pair, identifier or token — becomes "[redacted]". The result is bounded and applying it again changes
// nothing.
func SafeLogMessage(message string) string {
	if len(message) > maxLogMessageInput {
		// The cut word may be a fragment of a token; drop it.
		message = message[:maxLogMessageInput]
		if cut := strings.LastIndexAny(message, " \t\r\n"); cut >= 0 {
			message = message[:cut]
		} else {
			message = redactedWord
		}
	}
	var out strings.Builder
	previousRedacted := false
	for _, word := range strings.Fields(message) {
		safe, redacted := safeLogWord(word)
		if redacted && previousRedacted {
			continue
		}
		previousRedacted = redacted
		separator := 0
		if out.Len() > 0 {
			separator = 1
		}
		if out.Len()+separator+len(safe) > maxLogMessage {
			break
		}
		if separator == 1 {
			out.WriteByte(' ')
		}
		out.WriteString(safe)
	}
	return out.String()
}

func safeLogWord(word string) (string, bool) {
	if word == redactedWord {
		return word, true
	}
	core := strings.TrimRight(strings.TrimLeft(word, `("'`), `.,;:!?)"'`)
	if core == "" {
		// Bare punctuation, such as a dash between two clauses.
		if len(word) <= 2 && strings.Trim(word, `-.,;:!?()"'`) == "" {
			return word, false
		}
		return redactedWord, true
	}
	if len(core) > maxLogWord {
		return redactedWord, true
	}
	letters, digits, segment := 0, 0, 0
	for i := 0; i < len(core); i++ {
		switch c := core[i]; {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters++
			segment++
		case c >= '0' && c <= '9':
			digits++
			segment++
		case c == '_' || c == '-' || c == '\'':
			segment = 0
		default:
			return redactedWord, true
		}
		if segment > maxLogWordSegment {
			return redactedWord, true
		}
	}
	if digits > 0 && (letters > 0 || digits != len(core) || digits > 3) {
		return redactedWord, true
	}
	return word, false
}

// LogReporting implements LogSink.
func (r *Reporter) LogReporting() bool {
	return r != nil && r.enabled && r.client != nil && !r.fence.Closed()
}

// CaptureLog implements LogSink: one error event, under the same per-fault and hourly limits as CaptureFailure,
// grouped by message and source line.
func (r *Reporter) CaptureLog(entry LogEvent) {
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	message := SafeLogMessage(entry.Message)
	line := strconv.Itoa(entry.SourceLine)
	admitted, suppressed := r.flood.Admit(r.component + "/" + logCode + "/" + entry.SourceFile + ":" + line + "/" + message)
	if !admitted {
		r.droppedErrors.Add(1)
		return
	}
	if !r.permit(&r.sent, &r.droppedErrors, maxEvents) {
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
		"outcome": "failed", "support_reference": reference, "correlation_id": reference, "log_message": message,
	}
	if entry.Warning {
		tags["log_level"] = "warning"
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
	if total := entry.Suppressed + uint64(suppressed); total > 0 {
		tags["suppressed_events"] = strconv.FormatUint(min(total, uint64(1<<32-1)), 10)
	}
	r.client.CaptureEvent(&sentry.Event{
		Level: sentry.LevelError, Timestamp: entry.At, Message: message, Tags: tags,
		Exception: []sentry.Exception{{Type: logCode, Value: message}},
	}, nil, nil)
}

// FinishLogEvent restores what a log event adds to the sanitized fault event: its message as the title, its level,
// and grouping by message and source line (a fault groups by its classification instead). The message is filtered
// again here, at the export boundary.
func FinishLogEvent(clean, event *sentry.Event) {
	message := SafeLogMessage(event.Tags["log_message"])
	if message == "" {
		message = "error log"
	}
	clean.Message = message
	clean.Tags["log_message"] = message
	if event.Tags["log_level"] == "warning" {
		clean.Level = sentry.LevelWarning
		clean.Tags["log_level"] = "warning"
	}
	if suppressed := event.Tags["suppressed_events"]; validErrno(suppressed) {
		clean.Tags["suppressed_events"] = suppressed
	}
	clean.Exception = []sentry.Exception{{Type: logCode, Value: message}}
	clean.Fingerprint = []string{"paperboat-error-log", clean.Tags["component"], clean.Tags["source_file"], clean.Tags["source_function"], message}
}
