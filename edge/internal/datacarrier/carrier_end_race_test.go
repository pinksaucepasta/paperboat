package datacarrier

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	quic "github.com/quic-go/quic-go"
)

// A carrier whose QUIC connection died logs the connection's own cause, never closed_locally (a true local
// close still does): the serve path
// (runtime CarrierAssembly) defers server.Close() after its accept loop fails, and that Close races the
// session watch. On 2026-11-29 a 12 s blackout (an idle timeout) was logged closed_locally.
func TestQUICCarrierEndCauseSurvivesTheDeferredClose(t *testing.T) {
	for _, test := range []struct {
		name, want string
		end        func(carrier *Server, client *quic.Conn, dropped func())
	}{
		{"idle timeout", "idle_timeout", func(_ *Server, _ *quic.Conn, dropped func()) { dropped() }},
		{"peer application close", "closed_by_peer", func(_ *Server, client *quic.Conn, _ func()) { _ = client.CloseWithError(7, "peer done") }},
		{"true local close", "closed_locally", func(carrier *Server, _ *quic.Conn, _ func()) { _ = carrier.Close() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			clientTLS, serverTLS, _ := testEndpointCertificates(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			config := testCarrierConfig(4)
			config.QUICIdleTimeout = 400 * time.Millisecond
			listener, err := ListenQUIC(ctx, EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS,
				PeerBinding: func(tls.ConnectionState) (Identity, error) { return config.Identity, nil },
			}, config)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			dropped, address := endpointUDPBlackhole(t, listener.Addr().(*net.UDPAddr))
			client, err := quic.DialAddr(ctx, address, clientTLS, &quic.Config{MaxIdleTimeout: 2 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(0, "test finished")
			carrier, err := listener.Accept(ctx)
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan struct{})
			go func() { // the CarrierAssembly serve path: accept until the carrier fails, then a deferred Close
				defer close(served)
				defer carrier.Close()
				for {
					if _, err := carrier.AcceptControlStream(ctx); err != nil {
						return
					}
				}
			}()
			test.end(carrier, client, func() { dropped.Store(true) })
			select {
			case <-served:
			case <-time.After(30 * time.Second):
				t.Fatal("carrier did not end")
			}
			<-carrier.Done()
			if cause, _, _ := carrier.End(); cause != test.want {
				t.Fatalf("ended with %q, want %q", cause, test.want)
			}
		})
	}
}
