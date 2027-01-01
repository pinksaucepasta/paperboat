package tunnelmanager

import (
	"net"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestAnOriginThatIsDownIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	prior := streamFailures
	streamFailures = reporting.NewStreamFailureLog()
	t.Cleanup(func() { streamFailures = prior })
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	if response := servePublicOnce(t, address); !strings.Contains(string(response), "502 Bad Gateway") {
		t.Fatalf("response = %q", response)
	}
	diagnosticstest.Wants(t, events(), `"stage":"origin_roundtrip"`, `"cause":"connection_refused"`, `"message":`)
}
