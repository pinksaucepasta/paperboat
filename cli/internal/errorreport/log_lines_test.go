package errorreport

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestAWarningWithACauseIsSentOnceAndACancellationNever(t *testing.T) {
	_, logs, _ := gateCounts(t, func(r *Reporter) {
		sink := r.LogSink("paperboat-daemon", "").(reporting.LineSink)
		line := func(cause string) reporting.Line {
			return reporting.Line{Level: "warn", Message: "peer network copy not flushed", Fields: map[string]string{"cause": cause}}
		}
		sink.CaptureLine(line("resource_exhausted"))
		sink.CaptureLine(line("resource_exhausted"))
		sink.CaptureLine(line("context_canceled"))
		sink.CaptureLine(line(""))
	})
	if logs != 1 {
		t.Fatalf("%d lines sent, want 1", logs)
	}
}
