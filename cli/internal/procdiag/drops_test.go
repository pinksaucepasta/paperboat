package procdiag

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

func TestLocalDropsCountsTheFullDiagnosticLogQueue(t *testing.T) {
	before := LocalDrops().DiagnosticLogQueue
	for i := 0; i < 100_000 && diagnosticlog.Dropped() == before; i++ {
		diagnosticlog.TryInfo("flood")
	}
	if got := LocalDrops(); got.DiagnosticLogQueue <= before || got.ReportingEnabled {
		t.Fatalf("drops=%+v before=%d", got, before)
	}
}
