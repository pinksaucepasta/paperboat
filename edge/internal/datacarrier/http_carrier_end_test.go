package datacarrier

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/quic-go/quic-go/http3"
)

// Production carriers are yamux over one HTTP/3 CONNECT request, not native QUIC streams: how the connection under
// the request ended must still reach Server.End, which runtime_carrier_ended logs. On 2026-11-30 0 of 4 live carrier
// ends named a QUIC cause.
func TestHTTP3CONNECTCarrierEndCause(t *testing.T) {
	for _, test := range []struct {
		name, want string
		end        func(carrier *Server, transport *http3.Transport, endRequest context.CancelFunc, dropped func())
	}{
		{"idle timeout", "idle_timeout", func(_ *Server, _ *http3.Transport, _ context.CancelFunc, dropped func()) { dropped() }},
		{"peer closes the connection", "closed_by_peer", func(_ *Server, transport *http3.Transport, _ context.CancelFunc, _ func()) { _ = transport.Close() }},
		{"peer ends the request", "closed_by_peer", func(_ *Server, _ *http3.Transport, endRequest context.CancelFunc, _ func()) { endRequest() }},
		{"true local close", "closed_locally", func(carrier *Server, _ *http3.Transport, _ context.CancelFunc, _ func()) { _ = carrier.Close() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			clientTLS, serverTLS, _ := testEndpointCertificates(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			config := testCarrierConfig(4)
			config.QUICIdleTimeout = time.Second
			// The carrier's own keepalive (20 ms here, timed out by the 1 s write limit) must not race QUIC's idle
			// timeout after the blackhole: it fired first in 10 of 200 -race runs and ended the carrier with
			// keepalive_timeout. Production keeps it 20 s and more apart, as the default does.
			config.KeepAliveInterval = DefaultConfig().KeepAliveInterval
			identity := testCarrierIdentity()
			service, err := NewHTTPService(ctx, ServiceConfig{Carrier: config, QUIC: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS,
				PeerBinding: func(tls.ConnectionState) (Identity, error) { return identity, nil }}})
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			dropped, address := endpointUDPBlackhole(t, service.QUICAddr().(*net.UDPAddr))
			clientTLS.NextProtos = []string{"h3"}
			transport := &http3.Transport{TLSClientConfig: clientTLS}
			defer transport.Close()
			requestContext, endRequest := context.WithCancel(ctx)
			defer endRequest()
			bodyReader, bodyWriter := io.Pipe()
			defer bodyWriter.Close()
			request, err := http.NewRequestWithContext(requestContext, http.MethodConnect, "https://"+address+connectorprotocol.CarrierHTTPPath, bodyReader)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatalf("CONNECT: %v", err)
			}
			defer response.Body.Close()
			client, err := newTestClient(ctx, &testHTTPLink{Reader: response.Body, Writer: bodyWriter}, config)
			if err != nil {
				t.Fatalf("new yamux client: %v", err)
			}
			defer client.Close()
			carrier, err := service.Accept(ctx)
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			if err := client.Ping(ctx); err != nil {
				t.Fatalf("ping: %v", err)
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
			test.end(carrier, transport, endRequest, func() { dropped.Store(true) })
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
