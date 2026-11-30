package telemetry

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

type logRecorder struct {
	mu     sync.Mutex
	events []reporting.LogEvent
}

func (*logRecorder) LogReporting() bool { return true }
func (r *logRecorder) CaptureLog(event reporting.LogEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// An error event line is grouped and limited by the line that called Log, not by Log itself.
func TestErrorEventLineIsAnEventOfItsCallersLine(t *testing.T) {
	var out bytes.Buffer
	restore := CaptureLog(&out)
	defer restore()
	sink := &logRecorder{}
	stop := logging.Start(sink)
	defer stop()
	ctx := context.Background()
	Log(ctx, sharedtelemetry.SeverityError, "edge_route_reconcile_failed", sharedtelemetry.OutcomeFailed)
	Log(ctx, sharedtelemetry.SeverityError, "edge_set_failed", sharedtelemetry.OutcomeFailed, "attempt", 2)
	Log(ctx, sharedtelemetry.SeverityWarn, "edge_slow", sharedtelemetry.OutcomeFailed)
	Log(ctx, sharedtelemetry.SeverityDebug, "edge_detail", sharedtelemetry.OutcomeSuccess)
	logging.Flush(ctx)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.events) != 2 || sink.events[0].SourceLine == sink.events[1].SourceLine {
		t.Fatalf("events=%+v", sink.events)
	}
	for _, event := range sink.events {
		if event.SourceFile != "log_events_test.go" || !strings.HasSuffix(event.SourceFunction, "TestErrorEventLineIsAnEventOfItsCallersLine") {
			t.Fatalf("source=%q %q", event.SourceFile, event.SourceFunction)
		}
	}
	// The lines are what slog's JSON handler wrote before: three of them, the debug one filtered by level.
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"level":"ERROR","msg":"edge_route_reconcile_failed","schema":`) || !strings.Contains(lines[1], `"outcome":"failed","attempt":2}`) {
		t.Fatalf("lines=%q", lines)
	}
}
