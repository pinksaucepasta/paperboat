package errorreport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"syscall"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const idsTestUUID = "4f1c2a9e-0b7d-4a53-9d0e-2f6b8a1c7e55"

// addressesAndIDs are what the tracker must never see, and the local diagnostics must keep.
var addressesAndIDs = []string{"10.1.2.3", "10.1.2.3:443", "2001:db8::7", "192.0.2.9", "fe80::1", "machine_" + idsTestUUID, "tunnel_" + idsTestUUID, idsTestUUID}

func idsTestError() error {
	return fmt.Errorf("dial tcp 10.1.2.3:443 via [2001:db8::7]:22 from 192.0.2.9 and [fe80::1%%eth0]:53 for machine_%s on tunnel_%s: %w", idsTestUUID, idsTestUUID, syscall.ECONNREFUSED)
}

// A failure reaches the tracker as an event and as a log attribute; both carry placeholders, while the fault the local
// diagnostics observe keeps the full text.
func TestSentryGetsPlaceholdersForAddressesAndOwnIDsAndLocalDiagnosticsKeepThem(t *testing.T) {
	var local []Fault
	restore := InstallFaultObserver(func(_ context.Context, f Fault) { local = append(local, f) })
	defer restore()
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	r.CaptureFailure(context.Background(), "pb", "connect", "peer_connect", "transport_failed", idsTestError())
	r.Flush(context.Background())

	if len(local) != 1 {
		t.Fatalf("observed %d faults", len(local))
	}
	for _, original := range []string{"10.1.2.3:443", "[2001:db8::7]:22", "192.0.2.9", "machine_" + idsTestUUID, "tunnel_" + idsTestUUID} {
		if !strings.Contains(local[0].ErrorMessage, original) {
			t.Errorf("local diagnostics lost %q: %q", original, local[0].ErrorMessage)
		}
	}

	var tagged, logged int
	for _, event := range transport.Events() {
		if message, ok := event.Tags["error_message"]; ok {
			tagged++
			if !strings.Contains(message, "<ip>") || !strings.Contains(message, "<id>") {
				t.Errorf("event error_message=%q", message)
			}
		}
		for _, log := range event.Logs {
			if attribute, ok := log.Attributes["error_message"]; ok {
				logged++
				if message := attribute.AsString(); !strings.Contains(message, "<ip>") || !strings.Contains(message, "<id>") {
					t.Errorf("log error_message=%q", message)
				}
			}
		}
	}
	if tagged != 1 || logged != 1 {
		t.Fatalf("events with error_message=%d, logs with error_message=%d", tagged, logged)
	}
	encoded, err := json.Marshal(transport.Events())
	if err != nil {
		t.Fatal(err)
	}
	for _, original := range addressesAndIDs {
		if strings.Contains(string(encoded), original) {
			t.Errorf("exported payload carries %q: %s", original, encoded)
		}
	}
}

// A logged error reaches the tracker through the log sink, which reduces its text the same way.
func TestSentryLogEventGetsPlaceholdersForAddressesAndOwnIDs(t *testing.T) {
	transport := &recordingTransport{}
	reporter := newSignalReporter("https://public@example.invalid/1", "paperboat-test", transport, false, false, 0)
	bridge := logging.New(reporter.LogSink("paperboatd", supportref.New()), logging.Options{})
	defer bridge.Close()
	logger := slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil)))
	logger.Error("connect failed", "error", errors.New("dial tcp 10.1.2.3:443 for machine_"+idsTestUUID+": connection refused"))
	bridge.Flush(context.Background())
	if len(transport.events) == 0 {
		t.Fatal("no event")
	}
	if got := transport.events[0].Tags["error_message"]; got != "dial tcp <ip> for <id>: connection refused" {
		t.Errorf("error_message=%q", got)
	}
	encoded, _ := json.Marshal(transport.events)
	for _, original := range []string{"10.1.2.3", "machine_" + idsTestUUID, idsTestUUID} {
		if strings.Contains(string(encoded), original) {
			t.Errorf("exported payload carries %q", original)
		}
	}
}
