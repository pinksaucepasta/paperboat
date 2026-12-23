package tunnellease

import (
	"context"
	"io"
	"net"
	"testing"

	yamux "github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
)

// carriedVisitorStream is the host's end of a real yamux stream the edge opened.
func carriedVisitorStream(t *testing.T) (host, edge *yamux.Stream, edgeSession *yamux.Session) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	edgeConn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	hostConn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	edgeSession, err = yamux.Client(edgeConn, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	hostSession, err := yamux.Server(hostConn, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = edgeSession.Close(); _ = hostSession.Close() })
	edge, err = edgeSession.OpenStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edge.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	host, err = hostSession.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	return host, edge, edgeSession
}

func TestForwardRawTreatsAVisitorTheEdgeDroppedAsNormal(t *testing.T) {
	for name, test := range map[string]struct {
		drop   func(edge *yamux.Stream, session *yamux.Session)
		failed bool
	}{
		"visitor left":    {drop: func(edge *yamux.Stream, _ *yamux.Session) { _ = edge.Reset() }},
		"reset with code": {drop: func(edge *yamux.Stream, _ *yamux.Session) { _ = edge.ResetWithError(7) }, failed: true},
		"carrier lost":    {drop: func(_ *yamux.Stream, session *yamux.Session) { _ = session.CloseWithError(2) }, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			host, edge, session := carriedVisitorStream(t)
			origin, app := net.Pipe()
			defer app.Close()
			go func() {
				// Drop only once the first visitor byte reached the app, so forwarding is running.
				if _, err := app.Read(make([]byte, 1)); err == nil {
					test.drop(edge, session)
				}
			}()
			carrier := &DataCarrierLeaseCarrier{dialer: func(context.Context, LeaseTarget) (io.ReadWriteCloser, error) { return origin, nil }}
			err := carrier.forwardRaw(t.Context(), &connector.DataCarrierStream{}, host, LeaseTarget{Scheme: "tcp", Address: "app"}, false)
			if (err != nil) != test.failed {
				t.Fatalf("forward err=%v, want failure=%t", err, test.failed)
			}
		})
	}
}
