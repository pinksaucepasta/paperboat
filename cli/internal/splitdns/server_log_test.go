package splitdns

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// A handler panic and a failed accept are reported with a fixed cause, also when their line names a reset.
func TestGatewayServerLogReportsPanicsAndAcceptErrors(t *testing.T) {
	var seen []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { seen = append(seen, f) })
	defer restore()
	for _, line := range []string{
		"http: panic serving 127.0.0.1:5000: write: broken pipe\ngoroutine 1",
		"http: Accept error: accept tcp 127.100.0.1:443: connection reset by peer; retrying in 5ms",
	} {
		_, _ = gatewayServerLog{}.Write([]byte(line))
	}
	if len(seen) != 2 || seen[0].Code != "gateway_handler_panic" || seen[0].Stage != "gateway_serve" || seen[0].Cause != "process_panic" ||
		seen[1].Code != "gateway_accept_failed" || seen[1].Cause != "system_error" {
		t.Fatalf("faults=%#v", seen)
	}
}
