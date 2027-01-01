package recordings

import (
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
)

func TestAStoppedRecordingIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	if reason := recordingStopped(ReasonError, syscall.ENOSPC); reason != ReasonError {
		t.Fatalf("reason %q", reason)
	}
	diagnosticstest.Wants(t, events(), `"message":"a recording stopped before its end"`, `"reason":"error"`, `"cause":"resource_exhausted"`)
}
