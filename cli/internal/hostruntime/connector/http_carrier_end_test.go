package connector

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	quic "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// Production carriers are yamux over one HTTP/3 CONNECT request, so how the QUIC connection under that request ended
// has to reach the carrier's close line. It did not: 0 of 4 live carrier ends named a QUIC cause (2026-11-30).
func TestHTTP3CarrierCloseLineNamesWhyTheLinkEnded(t *testing.T) {
	for _, test := range []struct {
		name, cause string
		end         func(t *testing.T, peer *endTestPeer, carrier *DataCarrier)
	}{
		{"idle timeout", "idle_timeout", func(_ *testing.T, peer *endTestPeer, _ *DataCarrier) { peer.dropped.Store(true) }},
		{"peer closes the connection", "closed_by_peer", func(_ *testing.T, peer *endTestPeer, _ *DataCarrier) { _ = peer.server.Close() }},
		{"peer ends the request", "closed_by_peer", func(_ *testing.T, peer *endTestPeer, _ *DataCarrier) { close(peer.endRequest) }},
		{"local close", "", func(_ *testing.T, _ *endTestPeer, carrier *DataCarrier) { _ = carrier.Close() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := captureCarrierLines(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			peer, endpoint := startEndTestPeer(t)
			result, err := NewHTTPNetworkDialer(NetworkDialerConfig{QUIC: endpoint})(ctx, DataCarrierDialRequest{Transport: HTTP3, Identity: testDataCarrierIdentity()})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			if ip := remoteIP(result.Link); ip != "127.0.0.1" {
				t.Fatalf("edge address of the link = %q", ip)
			}
			carrier, err := NewDataCarrierClient(ctx, result.Link, DefaultDataCarrierConfig(), testDataCarrierIdentity())
			if err != nil {
				t.Fatal(err)
			}
			defer carrier.Close()
			if err := carrier.Ping(ctx); err != nil {
				t.Fatalf("ping: %v", err)
			}
			test.end(t, peer, carrier)
			select {
			case <-carrier.Done():
			case <-ctx.Done():
				t.Fatal("the carrier did not end")
			}
			line := log.line(t, "event=close", "carrier="+carrier.ID())
			if cause := lineValue(line, "cause"); cause != test.cause {
				t.Fatalf("cause = %q, want %q: %s", cause, test.cause, line)
			}
		})
	}
}

type endTestPeer struct {
	server     *http3.Server
	endRequest chan struct{}
	dropped    *atomic.Bool
}

// startEndTestPeer is an edge's HTTP/3 carrier endpoint behind a UDP relay that can go silent.
func startEndTestPeer(t *testing.T) (*endTestPeer, DataCarrierEndpointConfig) {
	t.Helper()
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	serverTLS.NextProtos = []string{"h3"}
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packet.Close() })
	peer := &endTestPeer{endRequest: make(chan struct{})}
	peer.server = &http3.Server{TLSConfig: serverTLS, QUICConfig: &quic.Config{MaxIdleTimeout: time.Second, MaxIncomingStreams: 16, MaxIncomingUniStreams: 3},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			link := &endTestServerLink{body: r.Body, writer: w}
			link.mu.Lock()
			session, err := newYamuxDataCarrierSession(link, DefaultDataCarrierConfig(), false)
			if err != nil {
				link.mu.Unlock()
				return
			}
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			link.mu.Unlock()
			select {
			case <-peer.endRequest:
				_ = r.Body.Close()
			case <-session.(*yamuxDataCarrierSession).session.CloseChan():
			case <-r.Context().Done():
			}
			link.stop()
		})}
	go func() { _ = peer.server.Serve(packet) }()
	t.Cleanup(func() { _ = peer.server.Close() })
	dropped, address := carrierUDPRelay(t, packet.LocalAddr().(*net.UDPAddr))
	peer.dropped = dropped
	identity := testDataCarrierIdentity()
	return peer, DataCarrierEndpointConfig{Address: address, TLS: clientTLS, ExpectedIdentity: identity, PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }}
}

func carrierUDPRelay(t *testing.T, target *net.UDPAddr) (*atomic.Bool, string) {
	t.Helper()
	front, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	back, err := net.DialUDP("udp", nil, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = back.Close() })
	dropped := &atomic.Bool{}
	var client atomic.Pointer[net.UDPAddr]
	go func() {
		buffer := make([]byte, 64<<10)
		for {
			n, from, err := front.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			client.Store(from)
			if !dropped.Load() {
				_, _ = back.Write(buffer[:n])
			}
		}
	}()
	go func() {
		buffer := make([]byte, 64<<10)
		for {
			n, err := back.Read(buffer)
			if err != nil {
				return
			}
			if to := client.Load(); to != nil && !dropped.Load() {
				_, _ = front.WriteToUDP(buffer[:n], to)
			}
		}
	}()
	return dropped, front.LocalAddr().String()
}

// endTestServerLink is the request's duplex byte link; nothing is written after the handler returns.
type endTestServerLink struct {
	body    io.ReadCloser
	writer  http.ResponseWriter
	mu      sync.Mutex
	stopped bool
}

func (l *endTestServerLink) Read(p []byte) (int, error) { return l.body.Read(p) }
func (l *endTestServerLink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return 0, io.ErrClosedPipe
	}
	n, err := l.writer.Write(p)
	if err == nil {
		l.writer.(http.Flusher).Flush()
	}
	return n, err
}
func (l *endTestServerLink) Close() error { return l.body.Close() }
func (l *endTestServerLink) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
}

func lineValue(line, key string) string {
	for _, field := range strings.Fields(line) {
		if value, found := strings.CutPrefix(field, key+"="); found {
			return value
		}
	}
	return ""
}
