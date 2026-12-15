package splitdns

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type deadListener struct{ net.Listener }

func (deadListener) Accept() (net.Conn, error) { return nil, errors.New("listener gone") }
func (deadListener) Close() error              { return nil }
func (deadListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// A gateway listener that dies leaves local and browser URLs failing: its end was discarded and is now captured;
// a server closed by Stop or RemovePortListener is no failure.
func TestGatewayListenerDeathIsCapturedAndAStopIsNot(t *testing.T) {
	errorreport.ResetGatewayReports()
	t.Cleanup(errorreport.ResetGatewayReports)
	t.Cleanup(errorreport.Install(nil))
	var captured []errorreport.Fault
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.Code == "gateway_accept_failed" {
			captured = append(captured, f)
		}
	}))
	stopped := &http.Server{}
	_ = stopped.Close()
	serveGateway(stopped, deadListener{})
	if len(captured) != 0 {
		t.Fatalf("a stopped server was reported: %+v", captured)
	}
	serveGateway(&http.Server{}, deadListener{})
	if len(captured) != 1 || captured[0].Stage != "gateway_serve" {
		t.Fatalf("a dead listener was not captured once: %+v", captured)
	}
}
