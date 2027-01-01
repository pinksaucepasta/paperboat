package recordings

import (
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
)

// The recording's folder is replaced by a file, so its last segment cannot be written.
func TestAStoppedRecordingIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	s, team := testService(t, Config{})
	state := start(t, s, team, "sess_1", 1<<20, "screen")
	if err := os.RemoveAll(s.dir(state.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.dir(state.ID), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.Output("sess_1", time.Now(), []byte("more"))
	_, _ = s.Stop("sess_1", "", ReasonStopped)
	diagnosticstest.Wants(t, events(), `"message":"a recording stopped before its end"`, `"reason":"error"`, `"cause":`)
}
