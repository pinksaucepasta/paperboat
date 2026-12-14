package datacarrier

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// tunnelledConn is one end of a carrier tunnel as the edge's HTTPS handler hands it over: its RemoteAddr is the
// outer socket's peer.
type tunnelledConn struct {
	net.Conn
	remote net.Addr
}

func (c tunnelledConn) RemoteAddr() net.Addr { return c.remote }

func tunnelPair(remote string) (edge, machine net.Conn) {
	a, b := net.Pipe()
	return tunnelledConn{Conn: a, remote: &net.TCPAddr{IP: net.ParseIP(remote), Port: 40000}}, b
}

// A tunnelled connection gets the TCP carrier's real mutual TLS, peer binding and HTTP/2 CONNECT, and the
// carrier sees the outer peer's address.
func TestHTTPServiceServesTunnelledCarrier(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	remotes := make(chan string, 1)
	service, err := NewHTTPService(ctx, ServiceConfig{Carrier: testCarrierConfig(2), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return testCarrierIdentity(), nil }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	// The machine's side: today's carrier client config, unchanged, over the tunnel conn.
	clientTLS.NextProtos = []string{"h2"}
	transport := h2OnlyTransport(clientTLS)
	transport.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		edge, machine := tunnelPair("203.0.113.7")
		if err := service.ServeTunnel(edge); err != nil {
			return nil, err
		}
		connection := tls.Client(machine, clientTLS)
		return connection, connection.HandshakeContext(ctx)
	}
	defer transport.CloseIdleConnections()
	service.h2.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remotes <- r.RemoteAddr
		service.handler(EndpointConfig{TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return testCarrierIdentity(), nil }}, "h2").ServeHTTP(w, r)
	})
	body, writer := io.Pipe()
	defer writer.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://carrier.example.test"+connectorprotocol.CarrierHTTPPath, body)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("CONNECT over the tunnel: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.TLS == nil || response.TLS.NegotiatedProtocol != "h2" || response.TLS.Version != tls.VersionTLS13 {
		t.Fatalf("status/TLS = %d/%+v, want 200 over TLS 1.3 h2", response.StatusCode, response.TLS)
	}
	if _, err := service.Accept(ctx); err != nil {
		t.Fatalf("accept the tunnelled carrier: %v", err)
	}
	if remote := <-remotes; remote != "203.0.113.7:40000" {
		t.Fatalf("carrier saw RemoteAddr %q, want the outer peer 203.0.113.7:40000", remote)
	}
}

// A tunnelled machine the admission refuses is refused in the handshake, reported with the outer peer's address.
func TestHTTPServiceTunnelledCarrierRefusalNamesOuterPeer(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	serverTLS.VerifyConnection = func(tls.ConnectionState) error { return RefusalUnknownMachine }
	failures := make(chan error, 4)
	service, err := NewHTTPService(t.Context(), ServiceConfig{Carrier: testCarrierConfig(1), OnFailure: func(_ context.Context, err error) { failures <- err },
		TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return testCarrierIdentity(), nil }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	edge, machine := tunnelPair("203.0.113.9")
	if err := service.ServeTunnel(edge); err != nil {
		t.Fatal(err)
	}
	clientTLS.NextProtos = []string{"h2"}
	connection := tls.Client(machine, clientTLS)
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	if err := connection.Handshake(); err == nil {
		if _, err := connection.Read(make([]byte, 1)); err == nil {
			t.Fatal("refused machine read data")
		}
	}
	_ = connection.Close()
	select {
	case got := <-failures:
		if !errors.Is(got, RefusalUnknownMachine) {
			t.Fatalf("failure = %v, want unknown_machine", got)
		}
		if _, remote := FailurePeer(got); remote != "203.0.113.9" {
			t.Fatalf("failure remote = %q, want the outer peer 203.0.113.9", remote)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("refused tunnelled handshake was not reported")
	}
}

// Tunnelled conns share the TCP carrier's per-address cap of unfinished handshakes; a closed service refuses.
func TestHTTPServiceTunnelHoldsTheHandshakeCap(t *testing.T) {
	_, serverTLS, _ := testEndpointCertificates(t)
	service, err := NewHTTPService(t.Context(), ServiceConfig{Carrier: testCarrierConfig(1), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return testCarrierIdentity(), nil }}})
	if err != nil {
		t.Fatal(err)
	}
	var machines []net.Conn
	defer func() {
		for _, m := range machines {
			_ = m.Close()
		}
	}()
	for i := range pendingHandshakesPerAddress {
		edge, machine := tunnelPair("198.51.100.1")
		machines = append(machines, machine) // never speaks: the handshake stays pending
		if err := service.ServeTunnel(edge); err != nil {
			t.Fatalf("tunnel %d: %v", i, err)
		}
	}
	edge, machine := tunnelPair("198.51.100.1")
	machines = append(machines, machine)
	if err := service.ServeTunnel(edge); !errors.Is(err, ErrCarrierTunnelRefused) {
		t.Fatalf("tunnel past the cap: %v, want ErrCarrierTunnelRefused", err)
	}
	if _, err := machine.Read(make([]byte, 1)); err == nil {
		t.Fatal("refused tunnel conn left open")
	}
	other, otherMachine := tunnelPair("198.51.100.2")
	machines = append(machines, otherMachine)
	if err := service.ServeTunnel(other); err != nil {
		t.Fatalf("another address: %v", err)
	}
	_ = service.Close()
	late, lateMachine := tunnelPair("198.51.100.3")
	machines = append(machines, lateMachine)
	if err := service.ServeTunnel(late); !errors.Is(err, ErrCarrierTunnelRefused) {
		t.Fatalf("closed service: %v, want ErrCarrierTunnelRefused", err)
	}
}
