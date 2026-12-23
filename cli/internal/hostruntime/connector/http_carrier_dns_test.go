package connector

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnscap"
)

// addressedConn reports the public address the fake network routed to a loopback listener.
type addressedConn struct {
	net.Conn
	remote net.Addr
}

func (c addressedConn) RemoteAddr() net.Addr { return c.remote }

// A network without UDP and without DNS: the HTTP/2 leg reaches the edge at the address it last verified there, TLS
// (edge name + pinned chain) refuses another server at a kept address, and live DNS moves the kept address back.
func TestHTTP2CarrierReachesTheEdgeAtItsKeptAddressWhileDNSIsDown(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	// The kept addresses are the process's: a private answer for the name drops this test's entry (dnscap.Verified).
	t.Cleanup(func() { dnscap.Verified("localhost", &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443}) })
	identity := testDataCarrierIdentity()
	serverTLS.NextProtos = []string{"h2"}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}), TLSConfig: serverTLS}
	go server.Serve(tls.NewListener(listener, serverTLS))
	defer server.Close()
	var impostorRequests atomic.Int32
	impostor := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { impostorRequests.Add(1) }))
	impostor.EnableHTTP2 = true
	impostor.StartTLS() // its certificate also names localhost, but no pinned root signed it
	defer impostor.Close()

	const edgeIP, impostorIP = "203.0.113.7", "203.0.113.66"
	routes := map[string]string{edgeIP: listener.Addr().String(), impostorIP: impostor.Listener.Addr().String()}
	var dnsUp atomic.Bool
	var mu sync.Mutex
	var dialed []string
	previous := carrierDial
	carrierDial = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, _ := net.SplitHostPort(address)
		if host != "localhost" && routes[host] == "" {
			return previous(ctx, network, address) // another test's own listener
		}
		mu.Lock()
		dialed = append(dialed, host)
		mu.Unlock()
		if host == "localhost" {
			if !dnsUp.Load() {
				return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
			}
			host = edgeIP
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, routes[host])
		if err != nil {
			return nil, err
		}
		return addressedConn{conn, net.TCPAddrFromAddrPort(netip.MustParseAddrPort(net.JoinHostPort(host, port)))}, nil
	}
	defer func() { carrierDial = previous }()
	took := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(dialed, " ")
		dialed = nil
		return out
	}

	endpoint := DataCarrierEndpointConfig{Address: "localhost:443", TLS: clientTLS, ExpectedIdentity: identity, PeerBinding: func(state tls.ConnectionState) (DataCarrierIdentity, error) {
		if len(state.VerifiedChains) == 0 {
			return DataCarrierIdentity{}, errors.New("unverified")
		}
		return identity, nil
	}}
	dial := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, err := NewHTTPNetworkDialer(NetworkDialerConfig{TCPMux: endpoint})(ctx, DataCarrierDialRequest{Transport: HTTP2, Identity: identity})
		if err == nil {
			_ = result.Link.Close()
		}
		return err
	}

	// The address the server verified is dialed first, whatever the name leads to; TLS still checks the name there.
	endpoint.Verified = netip.MustParseAddr(edgeIP)
	if err := dial(); err != nil {
		t.Fatalf("dial at the verified address: %v", err)
	}
	if got := took(); got != edgeIP || dnscap.Cached("localhost").IsValid() {
		t.Fatalf("dialed %q, want only the verified address and none kept for the name", got)
	}
	endpoint.Verified = netip.Addr{}
	if err := dial(); err == nil || took() != "localhost" {
		t.Fatalf("DNS down and nothing kept must fail at the lookup: %v", err)
	}
	dnsUp.Store(true)
	if err := dial(); err != nil {
		t.Fatalf("dial with DNS: %v", err)
	}
	if kept := dnscap.Cached("localhost"); kept.String() != edgeIP {
		t.Fatalf("live DNS kept %s, want %s", kept, edgeIP)
	}
	took()
	dnsUp.Store(false)
	endpoint.Verified = netip.MustParseAddr(impostorIP)
	if err := dial(); err != nil {
		t.Fatalf("another server at the verified address: %v", err)
	}
	if got := took(); got != impostorIP+" "+edgeIP || impostorRequests.Load() != 0 {
		t.Fatalf("dialed %q, want the verified address and then the name's", got)
	}
	endpoint.Verified = netip.Addr{}
	if err := dial(); err != nil {
		t.Fatalf("DNS down with a kept address: %v", err)
	}
	if got := took(); got != edgeIP {
		t.Fatalf("dialed %q, want only the kept address", got)
	}

	dnscap.Verified("localhost", &net.TCPAddr{IP: net.ParseIP(impostorIP), Port: 443}) // a kept address someone else now answers at
	if err := dial(); err == nil || took() != impostorIP+" localhost" || impostorRequests.Load() != 0 {
		t.Fatalf("an impostor at the kept address must be refused by TLS: %v, %d requests", err, impostorRequests.Load())
	}
	dnsUp.Store(true)
	if err := dial(); err != nil || took() != impostorIP+" localhost" || impostorRequests.Load() != 0 {
		t.Fatalf("live DNS must reach the edge past the impostor: %v", err)
	}
	if kept := dnscap.Cached("localhost"); kept.String() != edgeIP {
		t.Fatalf("live DNS kept %s, want %s", kept, edgeIP)
	}

	// The HTTP/3 leg kept the edge (quicdial records its verified address the same way), then UDP and DNS went away.
	dnscap.Verified("localhost", &net.UDPAddr{IP: net.ParseIP(impostorIP), Port: 443})
	dnscap.Verified("localhost", &net.UDPAddr{IP: net.ParseIP(edgeIP), Port: 443})
	took()
	dnsUp.Store(false)
	if err := dial(); err != nil || took() != edgeIP {
		t.Fatalf("DNS down with the address the HTTP/3 leg kept: %v", err)
	}
}

// The dial's deadline reaches the kept-address dial through the request context (which has none of its own): a kept
// address that never answers leaves the lookup half of a short attempt instead of all of it.
func TestHTTP2CarrierShortAttemptReachesTheLookupPastADeadKeptAddress(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	t.Cleanup(func() { dnscap.Verified("localhost", &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443}) })
	identity := testDataCarrierIdentity()
	serverTLS.NextProtos = []string{"h2"}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}), TLSConfig: serverTLS}
	go server.Serve(tls.NewListener(listener, serverTLS))
	defer server.Close()

	const deadIP = "203.0.113.9"
	previous := carrierDial
	carrierDial = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(address)
		switch host {
		case deadIP:
			<-ctx.Done() // a blackholed kept address
			return nil, ctx.Err()
		case "localhost":
			return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
		}
		return previous(ctx, network, address)
	}
	defer func() { carrierDial = previous }()
	dnscap.Verified("localhost", &net.TCPAddr{IP: net.ParseIP(deadIP), Port: 443})

	endpoint := DataCarrierEndpointConfig{Address: "localhost:443", TLS: clientTLS, ExpectedIdentity: identity, PeerBinding: func(state tls.ConnectionState) (DataCarrierIdentity, error) {
		return identity, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := NewHTTPNetworkDialer(NetworkDialerConfig{TCPMux: endpoint})(ctx, DataCarrierDialRequest{Transport: HTTP2, Identity: identity})
	if err != nil {
		t.Fatalf("a dead kept address must leave time for the lookup: %v", err)
	}
	_ = result.Link.Close()
}
