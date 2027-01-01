package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
)

const tunnelTestRuntimeDomain = "runtime.example.test"

func tunnelTestHost(t *testing.T) string {
	t.Helper()
	host, err := carrierTunnelHost("eu-alpha.nodes.example.test", tunnelTestRuntimeDomain)
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// The tunnel handler answers its exact name ahead of route lookup: no request for that name reaches the routes,
// every other request reaches them unchanged, and the outer leg's refusals hold.
func TestCarrierTunnelHandlerIsAheadOfRoutes(t *testing.T) {
	var routed atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { routed.Add(1); w.WriteHeader(http.StatusTeapot) })
	host := tunnelTestHost(t)
	if host != "eu-alpha."+tunnelTestRuntimeDomain {
		t.Fatalf("tunnel host = %q", host)
	}
	if _, err := carrierTunnelHost("192.0.2.1", tunnelTestRuntimeDomain); err == nil {
		t.Fatal("an address as the node's host named a tunnel")
	}
	if _, err := carrierTunnelHost("eu-alpha.nodes.example.test", ""); err == nil {
		t.Fatal("no runtime domain named a tunnel")
	}
	handler, err := withCarrierTunnel(carrierTunnelSpec{host: host, metrics: edgetelemetry.NewMetrics()}, next)
	if err != nil {
		t.Fatal(err)
	}
	upgrade := func(r *http.Request) *http.Request {
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		r.Header.Set("Sec-WebSocket-Protocol", carriertunnel.Subprotocol)
		return r
	}
	for _, c := range []struct {
		name   string
		req    *http.Request
		routed bool
	}{
		{"other host, tunnel path", upgrade(httptest.NewRequest(http.MethodGet, "https://app.tunnels.example.test"+carriertunnel.Path+"?to=edge", nil)), true},
		{"node name, tunnel path", upgrade(httptest.NewRequest(http.MethodGet, "https://eu-alpha.nodes.example.test"+carriertunnel.Path+"?to=edge", nil)), true},
		{"tunnel host, other path", httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil), false},
		{"tunnel host with port, other path", httptest.NewRequest(http.MethodGet, "https://"+host+":443/index.html", nil), false},
		{"POST", upgrade(httptest.NewRequest(http.MethodPost, "https://"+host+carriertunnel.Path+"?to=edge", nil)), false},
		{"Origin", func() *http.Request {
			r := upgrade(httptest.NewRequest(http.MethodGet, "https://"+host+carriertunnel.Path+"?to=edge", nil))
			r.Header.Set("Origin", "https://evil.example.test")
			return r
		}(), false},
		{"unknown target", upgrade(httptest.NewRequest(http.MethodGet, "https://"+host+carriertunnel.Path+"?to=server", nil)), false},
		{"edge target without a carrier", upgrade(httptest.NewRequest(http.MethodGet, "https://"+host+carriertunnel.Path+"?to=edge", nil)), false},
		{"no upgrade", httptest.NewRequest(http.MethodGet, "https://"+host+carriertunnel.Path+"?to=edge", nil), false},
	} {
		before := routed.Load()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, c.req)
		if got := routed.Load() != before; got != c.routed {
			t.Fatalf("%s: routed = %v, want %v (status %d)", c.name, got, c.routed, recorder.Code)
		}
		if !c.routed && recorder.Code < 400 {
			t.Fatalf("%s: status %d, want a refusal", c.name, recorder.Code)
		}
	}
}

// carrierTunnelTLS serves the tunnel name only with the platform wildcard config, and every other name with the base config.
func TestCarrierTunnelTLSUsesTheWildcard(t *testing.T) {
	wildcard, base := &tls.Certificate{}, &tls.Certificate{}
	config := carrierTunnelTLS("eu-alpha-c.runtime.example.test",
		&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return wildcard, nil }},
		&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return base, nil }})
	for name, want := range map[string]*tls.Certificate{"EU-alpha-c.runtime.example.test": wildcard, "app.runtime.example.test": base, "": base} {
		if got, _ := config.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); got != want {
			t.Fatalf("%q got the wrong certificate", name)
		}
	}
}

// tunnelEdge is a public 443 stand-in serving the tunnel handler with a certificate for the tunnel name, and a
// CONNECT proxy in front of it (the machine's corporate proxy): the outer leg's dial goes through it.
func tunnelEdge(t *testing.T, spec carrierTunnelSpec) (dial func(context.Context, carriertunnel.Target) (net.Conn, error)) {
	t.Helper()
	host := tunnelTestHost(t)
	spec.host = host
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("tunnel request reached the routes: %s %s", r.Host, r.URL.Path)
	})
	handler, err := withCarrierTunnel(spec, next)
	if err != nil {
		t.Fatal(err)
	}
	// The platform wildcard's stand-in: a server certificate naming the tunnel host, trusted by the machine.
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"*." + tunnelTestRuntimeDomain}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(nil, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	certificate := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certificate}, NextProtos: []string{"http/1.1"}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != host+":443" {
			http.Error(w, "unexpected proxy request", http.StatusBadRequest)
			return
		}
		upstream, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		downstream, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close() }()
		_, _ = io.Copy(downstream, upstream)
		_ = downstream.Close()
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return func(ctx context.Context, target carriertunnel.Target) (net.Conn, error) {
		raw, err := carriertunnel.URL(host, target)
		if err != nil {
			return nil, err
		}
		return carriertunnel.Dial(ctx, carriertunnel.DialConfig{URL: raw, Proxy: http.ProxyURL(proxyURL),
			TLS: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: host, NextProtos: []string{"http/1.1"}}})
	}
}

// A machine reaches the edge carrier through the tunnel with today's exact carrier mTLS: the carrier's own TLS
// config, machine-key admission and HTTP/2 CONNECT, and the carrier sees the outer socket's peer.
func TestCarrierTunnelReachesTheEdgeCarrier(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	machinePublic, machinePrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	identity := datacarrier.Identity{AccountID: "account_a", HostID: "host_a", TunnelID: "tunnel_a", ConnectorID: "connector_a", SessionID: "session_a", ProcessGeneration: 1, Generation: 1}
	failures := make(chan error, 4)
	admitted := func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 || !machinePublic.Equal(state.PeerCertificates[0].PublicKey) {
			return datacarrier.RefusalUnknownMachine
		}
		return nil
	}
	serverTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{dynamicCarrierCertificate(t, "edge-carrier", nil, nil)}, ClientAuth: tls.RequireAnyClientCert, VerifyConnection: admitted}
	tcp, quic := dynamicCarrierListenAddresses(t)
	_ = quic
	carrierConfig := datacarrier.DefaultConfig()
	carrierConfig.Authorize = datacarrier.AuthorizerFunc(func(context.Context, datacarrier.Identity, datacarrier.StreamOpen) error { return nil })
	service, err := datacarrier.NewHTTPService(ctx, datacarrier.ServiceConfig{Carrier: carrierConfig, OnFailure: func(_ context.Context, err error) { failures <- err },
		TCP: &datacarrier.EndpointConfig{Address: tcp, TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (datacarrier.Identity, error) { return identity, nil }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	dial := tunnelEdge(t, carrierTunnelSpec{carrier: service})

	carrierClient := func(public ed25519.PublicKey, private ed25519.PrivateKey) *http.Transport {
		transport := h2OnlyTransport(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{dynamicCarrierCertificate(t, "machine", public, private)},
			InsecureSkipVerify: true, // This fixture's carrier certificate is self-signed.
			NextProtos:         []string{"h2"}})
		transport.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			outer, err := dial(ctx, carriertunnel.TargetEdge)
			if err != nil {
				return nil, err
			}
			inner := tls.Client(outer, transport.TLSClientConfig)
			if err := inner.HandshakeContext(ctx); err != nil {
				_ = outer.Close()
				return nil, err
			}
			return inner, nil
		}
		t.Cleanup(transport.CloseIdleConnections)
		return transport
	}

	// The admitted machine's carrier.
	reader, writer := io.Pipe()
	defer writer.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://carrier.example.test", reader)
	if err != nil {
		t.Fatal(err)
	}
	response, err := carrierClient(machinePublic, machinePrivate).RoundTrip(request)
	if err != nil {
		t.Fatalf("carrier CONNECT through the tunnel: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.TLS == nil || response.TLS.Version != tls.VersionTLS13 || response.TLS.NegotiatedProtocol != "h2" {
		t.Fatalf("carrier answer %d over %+v, want 200 over TLS 1.3 h2", response.StatusCode, response.TLS)
	}
	server, err := service.Accept(ctx)
	if err != nil {
		t.Fatalf("accept the tunnelled carrier: %v", err)
	}
	if server.Identity() != identity {
		t.Fatalf("carrier identity = %+v", server.Identity())
	}

	// A machine the admission does not know is refused in the inner handshake, named with the outer peer's address.
	otherReader, otherWriter := io.Pipe()
	defer otherWriter.Close()
	request, err = http.NewRequestWithContext(ctx, http.MethodConnect, "https://carrier.example.test", otherReader)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := carrierClient(nil, nil).RoundTrip(request); err == nil {
		_ = response.Body.Close()
		t.Fatalf("an unadmitted machine got %d", response.StatusCode)
	}
	select {
	case failure := <-failures:
		if !errors.Is(failure, datacarrier.RefusalUnknownMachine) {
			t.Fatalf("failure = %v, want unknown_machine", failure)
		}
		if _, remote := datacarrier.FailurePeer(failure); remote != "127.0.0.1" {
			t.Fatalf("failure names %q, want the outer peer 127.0.0.1", remote)
		}
	case <-ctx.Done():
		t.Fatal("refused tunnelled handshake was not reported")
	}
}

// to=relay dials the configured loopback address, writes the outer client's address first and then carries
// bytes both ways; a node without a relay there refuses.
func TestCarrierTunnelSplicesToTheRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	relay, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	clients := make(chan netip.AddrPort, 1)
	go func() {
		conn, err := relay.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		client, err := carriertunnel.ReadPreamble(reader)
		if err != nil {
			t.Errorf("relay preamble: %v", err)
			return
		}
		clients <- client
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, strings.ToUpper(line))
	}()
	dial := tunnelEdge(t, carrierTunnelSpec{relay: relay.Addr().String()})
	outer, err := dial(ctx, carriertunnel.TargetRelay)
	if err != nil {
		t.Fatalf("relay tunnel: %v", err)
	}
	defer outer.Close()
	_ = outer.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(outer, "client hello\n"); err != nil {
		t.Fatal(err)
	}
	answer := make([]byte, len("CLIENT HELLO\n"))
	if _, err := io.ReadFull(outer, answer); err != nil || !bytes.Equal(answer, []byte("CLIENT HELLO\n")) {
		t.Fatalf("relay answer %q, %v", answer, err)
	}
	if client := <-clients; client.Addr() != netip.MustParseAddr("127.0.0.1") || client.Port() == 0 {
		t.Fatalf("preamble client = %v, want the outer peer 127.0.0.1:<port>", client)
	}

	// Nothing listens: the tunnel is refused, not left open.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	dial = tunnelEdge(t, carrierTunnelSpec{relay: address})
	if conn, err := dial(ctx, carriertunnel.TargetRelay); err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Fatal("a tunnel with no relay behind it carried data")
		}
		_ = conn.Close()
	}
}
