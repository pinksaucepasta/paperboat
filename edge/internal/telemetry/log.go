package telemetry

import (
	"context"
	"io"
	"log/slog"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

var eventLog = logging.JSON(os.Stderr)

// Log writes one edge event line to stderr in the edge_event schema, the form of every line the
// edge process prints (route_lifecycle uses the same fields). Callers pass only fixed codes and
// bounded values in attrs.
func Log(ctx context.Context, severity sharedtelemetry.EventSeverity, name string, outcome sharedtelemetry.EventOutcome, attrs ...any) {
	level := slog.LevelInfo
	switch severity {
	case sharedtelemetry.SeverityWarn:
		level = slog.LevelWarn
	case sharedtelemetry.SeverityError:
		level = slog.LevelError
	case sharedtelemetry.SeverityDebug:
		level = slog.LevelDebug
	}
	args := append([]any{"schema", sharedtelemetry.EventSchemaV1, "at", time.Now().UTC(), "severity", string(severity),
		"component", "paperboat-edge", "operation", name, "name", name, "code", name, "outcome", string(outcome)}, attrs...)
	if ctx == nil {
		ctx = context.Background()
	}
	handler := eventLog.Handler()
	if !handler.Enabled(ctx, level) {
		return
	}
	// The record names Log's caller, not this line: an error event is titled, grouped and limited by it.
	var caller [1]uintptr
	runtime.Callers(2, caller[:])
	record := slog.NewRecord(time.Now(), level, name, caller[0])
	record.Add(args...)
	_ = handler.Handle(ctx, record)
}

// CaptureLog sends event lines to w instead of stderr and returns the restore function. For tests that assert on what
// the edge logged; not safe to call concurrently with Log.
func CaptureLog(w io.Writer) (restore func()) {
	previous := eventLog
	eventLog = logging.JSON(w)
	return func() { eventLog = previous }
}
