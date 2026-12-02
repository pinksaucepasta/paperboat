package tailnet

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
)

// The recorder drops an event the validator rejects; the G-45 net_blip check depends on both being kept.
func TestRelayAdmissionEventsAreRecorded(t *testing.T) {
	for _, c := range []struct{ code, severity string }{{RelayAdmissionDeniedCode, "warning"}, {RelayAdmissionRestoredCode, "info"}} {
		if _, err := diagnostics.NewEvent(time.Now(), "peer_transport", c.code, c.severity, relayAdmissionFields(c.code, 7)); err != nil {
			t.Fatalf("%s rejected: %v", c.code, err)
		}
		recorder := diagnostics.NewMemoryRecorder()
		recordRelayAdmission(diagnostics.WithRecorder(context.Background(), recorder), c.code, c.severity, 7)
		recent := recorder.Recent()
		if len(recent) != 1 || recent[0].Code != c.code || recent[0].Fields["generation"] != "7" {
			t.Fatalf("recent = %+v, want one %s event", recent, c.code)
		}
	}
	recordRelayAdmission(context.Background(), RelayAdmissionDeniedCode, "warning", 7) // no recorder: no panic
}
