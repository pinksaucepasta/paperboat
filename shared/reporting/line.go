package reporting

import (
	"context"
	"log/slog"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"

	"github.com/pinksaucepasta/paperboat/shared/redact"
)

// Line is a line of a program's log as an error tracker gets it: the message in the programs' own words and the fields named
// here, each only in the form it is meant to have. Any other field, such as a name, an address or an id, stays in the journal.
type Line struct {
	At        time.Time         `json:"at"`
	Level     string            `json:"level"` // info, warn or error
	Message   string            `json:"message"`
	Reference string            `json:"support_reference,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// LineSink receives the log lines of a program from shared/logging.
type LineSink interface {
	// AdmitLine is whether one more line may be sent now; the line is read only then.
	AdmitLine() bool
	// CaptureLine sends it. It never waits.
	CaptureLine(Line)
}

const (
	// MaxLinesPerMinute is how many lines a program sends; the others are counted and stay in its journal.
	MaxLinesPerMinute = 60
	maxLineMessage    = 200
	// LinesDropped is the field in which a line carries how many before it were left out.
	LinesDropped = "lines_dropped"
)

// lineFields is every field a line may have.
var lineFields = func() map[string]*regexp.Regexp {
	word := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	number := regexp.MustCompile(`^(true|false|-?[0-9]{1,15}(\.[0-9]{1,6})?|([0-9]{1,6}(\.[0-9]{1,9})?(h|m|s|ms|µs|ns)){1,4})$`)
	fields := map[string]*regexp.Regexp{
		"route":       regexp.MustCompile(`^([A-Z]+ )?/[A-Za-z0-9_{}./$-]{0,160}$`), // the pattern, never the address that was asked
		"version":     regexp.MustCompile(`^20[0-9]{2}\.[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,4}$`),
		"old_version": regexp.MustCompile(`^20[0-9]{2}\.[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,4}$`),
		"error":       regexp.MustCompile(`^[^\x00-\x1f]{1,1000}$`), // reduced to the programs' own words, as an error report's
	}
	for _, name := range strings.Fields(`action cause class code component delivery error_type flush_status kind method operation outcome phase
		reason refusal resource_kind role server sqlstate stage state step topic worker`) {
		fields[name] = word
	}
	for _, name := range strings.Fields(`aborted absorbed attempt attempts build_ms cache_hit canceled candidates client_gone connectable count
		delay draining duration_ms failures generation_ms interval kept known live lock_wait_ms moved open_streams peers recovered refusals
		removed_count retry_in routes served sign_ms status streak_failures streak_seconds suppressed taken teams took total_ms tunnels
		upstream waited_ms warmed window sdk_http_failures sdk_submissions_dropped ` + LinesDropped) {
		fields[name] = number
	}
	return fields
}()

// IsLineField is whether a line can have the field name.
func IsLineField(name string) bool { return lineFields[name] != nil }

// LineField is a field's value for a line, "" when the field stays in the journal.
func LineField(attr slog.Attr) string {
	shape := lineFields[attr.Key]
	if shape == nil || attr.Key == "error" {
		return ""
	}
	switch attr.Value.Kind() {
	case slog.KindAny, slog.KindLogValuer, slog.KindGroup, slog.KindTime:
		return ""
	}
	if value := attr.Value.String(); shape.MatchString(value) {
		return value
	}
	return ""
}

// Clean is the line with only what a line may hold, whoever made it; false when nothing of it is left.
func (l Line) Clean() (Line, bool) {
	clean := Line{At: l.At, Level: l.Level, Fields: map[string]string{}}
	if l.Level != "info" && l.Level != "warn" && l.Level != "error" || len(l.Message) > maxLineMessage {
		return Line{}, false
	}
	if clean.Message = redact.ExportErrorText(l.Message); clean.Message == "" {
		return Line{}, false
	}
	if validReference(l.Reference) {
		clean.Reference = l.Reference
	}
	for name, value := range l.Fields {
		if name == "error" {
			value = redact.ExportErrorText(value)
		}
		if shape := lineFields[name]; shape != nil && shape.MatchString(value) {
			clean.Fields[name] = value
		}
	}
	return clean, true
}

// WithDropped is the line that also says how many were left out before it, dropped in all, of which told are already said.
func (l Line) WithDropped(dropped uint64, told *atomic.Uint64) Line {
	if missed := dropped - told.Swap(dropped); missed > 0 && missed <= dropped {
		l.Fields = maps.Clone(l.Fields)
		if l.Fields == nil {
			l.Fields = map[string]string{}
		}
		l.Fields[LinesDropped] = strconv.FormatUint(missed, 10)
	}
	return l
}

// Emit hands the line to the SDK of ctx's hub, which sends lines in batches of its own and drops what it has no room for.
func (l Line) Emit(ctx context.Context) {
	logger := sentry.NewLogger(ctx)
	entry := logger.Info()
	switch l.Level {
	case "warn":
		entry = logger.Warn()
	case "error":
		entry = logger.Error()
	}
	for name, value := range l.Fields {
		entry = entry.String(name, value)
	}
	if l.Reference != "" {
		entry = entry.String("support_reference", l.Reference)
	}
	entry.Emit(l.Message)
}

// CleanLog is the export boundary of log lines: log as a clean line with the program's own attrs, nothing the SDK added.
func CleanLog(log *sentry.Log, attrs map[string]attribute.Value) *sentry.Log {
	if log == nil {
		return nil
	}
	line, severity := Line{Message: log.Body, Level: "info", Reference: log.Attributes["support_reference"].AsString(), Fields: map[string]string{}}, sentry.LogSeverityInfo
	switch log.Level {
	case sentry.LogLevelWarn:
		line.Level, severity = "warn", sentry.LogSeverityWarning
	case sentry.LogLevelError:
		line.Level, severity = "error", sentry.LogSeverityError
	}
	for name := range lineFields {
		if value, ok := log.Attributes[name]; ok {
			line.Fields[name] = value.AsString()
		}
	}
	line, ok := line.Clean()
	if !ok {
		return nil
	}
	clean := map[string]attribute.Value{}
	for name, value := range line.Fields {
		clean[name] = attribute.StringValue(value)
	}
	if line.Reference != "" {
		clean["support_reference"] = attribute.StringValue(line.Reference)
		line.Message += " " + line.Reference // a tracker searches the text only
	}
	maps.Copy(clean, attrs)
	return &sentry.Log{Timestamp: log.Timestamp, TraceID: log.TraceID, SpanID: log.SpanID, Level: log.Level, Severity: severity, Body: line.Message, Attributes: clean}
}

// AdmitLine implements LineSink.
func (r *Reporter) AdmitLine() bool {
	return r.LogReporting() && r.logs && r.permit(&r.logsSent, &r.droppedLogs, MaxLinesPerMinute)
}

// CaptureLine implements LineSink: to the node's server when its errors go there.
func (r *Reporter) CaptureLine(line Line) {
	if !r.beginSubmit() {
		return
	}
	defer r.fence.End()
	line = line.WithDropped(r.droppedLogs.Load(), &r.toldLogs)
	if r.server != nil {
		if clean, ok := line.Clean(); ok {
			r.server.SendLine(clean)
		}
		return
	}
	line.Emit(sentry.SetHubOnContext(context.Background(), r.hub))
}
