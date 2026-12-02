package tailnet

import (
	"strconv"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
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

func recordRelayAdmission(recorder *diagnostics.Recorder, code, severity string, generation uint64) {
	if recorder != nil {
		_ = recorder.Record("peer_transport", code, severity, relayAdmissionFields(code, generation))
	}
}

// relayAdmission is the announced admission state. It belongs to the Authority, not to one recovery loop: a change of
// this machine's own identity drops the loop (installLocked -> dropLocked) and the next dial builds a new one, which
// must still announce that relays accept the machine again (G-45, run 20261202T142649Z: denied, never restored).
type relayAdmission struct {
	// recorder receives the events: from any PrepareRegional caller that carries one (a peer wake dials on
	// context.Background).
	recorder    atomic.Pointer[diagnostics.Recorder]
	deniedSince atomic.Int64 // unix nanoseconds when the announced denial began; 0 when none is announced
}

// denied announces that every relay refused this machine, once per refused state.
func (s *relayAdmission) denied(generation uint64) {
	if s.deniedSince.CompareAndSwap(0, time.Now().UnixNano()) {
		recordRelayAdmission(s.recorder.Load(), RelayAdmissionDeniedCode, "warning", generation)
	}
}

// restored announces that a relay accepts this machine again, if a denial was announced.
func (s *relayAdmission) restored(generation uint64) {
	if since := s.deniedSince.Swap(0); since != 0 {
		diagnosticlog.TryInfo("relays accept this machine again", "refused_for", time.Since(time.Unix(0, since)).Round(time.Second).String())
		recordRelayAdmission(s.recorder.Load(), RelayAdmissionRestoredCode, "info", generation)
	}
}
