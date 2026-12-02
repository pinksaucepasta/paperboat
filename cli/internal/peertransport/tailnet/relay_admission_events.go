package tailnet

import (
	"context"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
)

// Diagnostics codes for the relay admission state: every relay refused this machine, and relays accept it again.
// They are recorded once per state change (G-45 net_blip reads them from the diagnostics events).
const (
	RelayAdmissionDeniedCode   = "relay_admission_denied"
	RelayAdmissionRestoredCode = "relay_admission_restored"
)

// relayAdmissionFields are the event's fields; every key must be one the diagnostics event validator allows.
func relayAdmissionFields(code string, generation uint64) map[string]string {
	outcome := "denied"
	if code == RelayAdmissionRestoredCode {
		outcome = "restored"
	}
	return map[string]string{"operation": "relay_admission", "outcome": outcome, "generation": strconv.FormatUint(generation, 10)}
}

func recordRelayAdmission(ctx context.Context, code, severity string, generation uint64) {
	if recorder := diagnostics.FromContext(ctx); recorder != nil {
		_ = recorder.Record("peer_transport", code, severity, relayAdmissionFields(code, generation))
	}
}
