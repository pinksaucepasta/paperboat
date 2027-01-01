package diagnostics

import (
	"context"
	"log/slog"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// LogHandler records a process's log lines: where each was logged, what it said in the programs' own words and why it
// failed. It is where a line without a schema of its own ends up.
type LogHandler struct {
	Recorder             *Recorder
	Component, Reference string
}

func (h LogHandler) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelInfo }
func (h LogHandler) WithAttrs([]slog.Attr) slog.Handler               { return h }
func (h LogHandler) WithGroup(string) slog.Handler                    { return h }

func (h LogHandler) Handle(ctx context.Context, record slog.Record) error {
	severity := "info"
	if record.Level >= slog.LevelError {
		severity = "error"
	} else if record.Level >= slog.LevelWarn {
		severity = "warning"
	}
	fields := map[string]string{"component": h.Component, "operation": "log"}
	SourceFields(record, fields)
	describeLog(record, fields)
	reference := supportref.FromContext(ctx)
	if reference == "" {
		reference = h.Reference
	}
	return h.Recorder.RecordWithSupportReference("logging", "unclassified_log", severity, reference, fields)
}

// SourceFields adds where record was logged.
func SourceFields(record slog.Record, fields map[string]string) {
	if record.PC == 0 {
		return
	}
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	if file := reporting.SafeSourceFile(frame.File); file != "" {
		fields["source_file"] = file
	}
	if function := SourceIdentifier(frame.Function, 128); function != "" {
		fields["source_function"] = function
	}
	if frame.Line > 0 {
		fields["source_line"] = strconv.Itoa(frame.Line)
	}
}

// SourceIdentifier is the last element of value with only the characters of a Go name, cut at maximum.
func SourceIdentifier(value string, maximum int) string {
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		value = value[index+1:]
	}
	value = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.-", r) {
			return r
		}
		return -1
	}, value)
	if len(value) > maximum {
		value = value[:maximum]
	}
	return value
}

// logWords are the attributes of any log line that may be kept, each only as a lower-case word of the programs' own.
var logWords = []string{"code", "stage", "reason", "cause", "kind", "state", "outcome"}

var logWord = regexp.MustCompile(`^[a-z]+([_.][a-z]+)*$`)

// describeLog adds what a log line said and why it failed. Nothing else of it is read: the message only from our own
// code and reduced to the programs' own words, an error only as its cause and type, never its text, and no LogValuer.
func describeLog(record slog.Record, fields map[string]string) {
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	if strings.HasPrefix(frame.Function, "main.") || strings.HasPrefix(frame.Function, "github.com/pinksaucepasta/paperboat/") {
		if message := redact.ErrorText(record.Message); message != "" {
			fields["message"] = message
		}
	}
	record.Attrs(func(attr slog.Attr) bool {
		switch kind := attr.Value.Kind(); {
		case kind == slog.KindAny:
			// The first error names the cause, as for the error tracker.
			if err, ok := attr.Value.Any().(error); ok && fields["error_type"] == "" {
				projection := reporting.Project(err, reporting.Options{})
				fields["cause"], fields["error_type"] = projection.Cause, projection.ErrorType
				if projection.Errno > 0 {
					fields["errno"] = strconv.Itoa(projection.Errno)
				}
				if projection.HTTPStatus >= 400 {
					fields["http_status"] = strconv.Itoa(projection.HTTPStatus)
				}
			}
		case kind == slog.KindString:
			value := attr.Value.String()
			if attr.Key == "error_type" && reporting.ValidErrorType(value) ||
				slices.Contains(logWords, attr.Key) && len(value) <= 64 && logWord.MatchString(value) {
				fields[attr.Key] = value
			}
		case (kind == slog.KindInt64 || kind == slog.KindUint64) && (attr.Key == "duration_ms" || attr.Key == "bytes" || attr.Key == "errno"):
			fields[attr.Key] = attr.Value.String()
		}
		return true
	})
	// An event holds sixteen fields.
	for _, key := range []string{"bytes", "duration_ms", "kind", "state", "outcome"} {
		if len(fields) > 16 {
			delete(fields, key)
		}
	}
}
