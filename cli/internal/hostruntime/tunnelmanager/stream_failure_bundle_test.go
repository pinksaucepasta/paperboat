package tunnelmanager

import (
	"context"
	"net"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
)

func TestAnOriginThatIsDownIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	_, err = net.Dial("tcp", address)
	if err == nil {
		t.Skip("something else took the port")
	}
	ctx, end := beginOriginStream(context.Background(), "route_bundle", "http", "request_bundle")
	end.record("target_connect", err)
	end.finish(context.WithoutCancel(ctx), "target_connect", nil)
	diagnosticstest.Wants(t, events(), `"stage":"target_connect"`, `"cause":"connection_refused"`, `"message":`)
}
