package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"log/slog"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// retainHTTPEnd keeps the bounded labels of a local server's end line (shared/httpaccess): which server, the status,
// the error code and the duration. The route, the host digest and every other record stay out.
func retainHTTPEnd(record slog.Record, fields map[string]string) bool {
	if record.Message != httpaccess.Message || record.PC == 0 {
		return false
	}
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	if !strings.Contains(frame.Function, "/shared/httpaccess.") {
		return false
	}
	names := map[string]string{"server": "stage", "status": "http_status", "code": "reason", "duration_ms": "duration_ms", "suppressed": "dropped"}
	record.Attrs(func(attr slog.Attr) bool {
		if name := names[attr.Key]; name != "" {
			if value := attr.Value.String(); value != "" && diagnostics.SourceIdentifier(value, 128) == value {
				fields[name] = value
			}
		}
		return true
	})
	return true
}
