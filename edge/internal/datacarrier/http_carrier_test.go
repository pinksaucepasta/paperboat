package datacarrier

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/quic-go/quic-go/http3"
)

func TestHTTPServiceAcceptsRealHTTP2AndHTTP3CONNECT(t *testing.T) {
	for _, protocol := range []string{"h2", "h3"} {
		t.Run(protocol, func(t *testing.T) {
			clientTLS, serverTLS, _ := testEndpointCertificates(t)
			identity := testCarrierIdentity()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			endpoint := EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(state tls.ConnectionState) (Identity, error) { return identity, nil }}
			config := ServiceConfig{Carrier: testCarrierConfig(2)}
			if protocol == "h2" {
				config.TCP = &endpoint
			} else {
				config.QUIC = &endpoint
			}
			service, err := NewHTTPService(ctx, config)
			if err != nil {
				t.Fatalf("new HTTP service: %v", err)
			}
			defer service.Close()

			var roundTripper http.RoundTripper
			var closeTransport func()
			var address string
			if protocol == "h2" {
				clientTLS.NextProtos = []string{"h2"}
				transport := h2OnlyTransport(clientTLS)
				roundTripper, closeTransport, address = transport, transport.CloseIdleConnections, service.TCPAddr().String()
			} else {
				clientTLS.NextProtos = []string{"h3"}
				transport := &http3.Transport{TLSClientConfig: clientTLS}
				roundTripper, closeTransport, address = transport, func() { _ = transport.Close() }, service.QUICAddr().String()
			}
			defer closeTransport()
			bodyReader, bodyWriter := io.Pipe()
			defer bodyWriter.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+address+connectorprotocol.CarrierHTTPPath, bodyReader)
			if err != nil {
				t.Fatal(err)
			}
			response, err := roundTripper.RoundTrip(req)
			if err != nil {
				t.Fatalf("CONNECT: %v", err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK || response.TLS == nil || response.TLS.NegotiatedProtocol != protocol {
				t.Fatalf("status/TLS = %d/%v", response.StatusCode, response.TLS)
			}
			server, err := service.Accept(ctx)
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			client, err := newTestClient(ctx, &testHTTPLink{Reader: response.Body, Writer: bodyWriter}, config.Carrier)
			if err != nil {
				t.Fatalf("new yamux client: %v", err)
			}
			stream, err := server.OpenStream(ctx, testStreamOpen("route-a", "http-connect"))
			if err != nil {
				t.Fatalf("open stream: %v", err)
			}
			accepted, _, err := client.AcceptStream(ctx)
			if err != nil {
				t.Fatalf("accept stream: %v", err)
			}
			if _, err := io.WriteString(stream, "duplex"); err != nil {
				t.Fatal(err)
			}
			buffer := make([]byte, 6)
			if _, err := io.ReadFull(accepted, buffer); err != nil || string(buffer) != "duplex" {
				t.Fatalf("read = %q, %v", buffer, err)
			}
			_ = accepted.Close()
			_ = stream.Close()
			_ = client.Close()
			if err := server.Close(); err != nil && !errors.Is(err, ErrCarrierClosed) {
				t.Fatalf("close accepted server: %v", err)
			}
		})
	}
}

type testHTTPLink struct {
	io.Reader
	io.Writer
}

func (l *testHTTPLink) Close() error { return nil }

// h2OnlyTransport speaks HTTP/2 only, so a carrier CONNECT is never downgraded to HTTP/1.
func h2OnlyTransport(config *tls.Config) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	return &http.Transport{TLSClientConfig: config, Protocols: protocols}
}

func TestHTTPServiceRejectsPeerBinding(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	service, err := NewHTTPService(ctx, ServiceConfig{Carrier: testCarrierConfig(1), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return Identity{}, ErrIdentityMismatch }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	clientTLS.NextProtos = []string{"h2"}
	transport := h2OnlyTransport(clientTLS)
	defer transport.CloseIdleConnections()
	reader, writer := io.Pipe()
	defer writer.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, reader)
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("CONNECT: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.StatusCode)
	}
}

func TestHTTPServiceFatalListenerPreservesCause(t *testing.T) {
	_, serverTLS, _ := testEndpointCertificates(t)
	service, err := NewHTTPService(t.Context(), ServiceConfig{Carrier: testCarrierConfig(1), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return testCarrierIdentity(), nil }}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.tcp.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = service.Accept(ctx)
	if !errors.Is(err, net.ErrClosed) || !errors.Is(err, errCarrierListener) || errors.Is(err, ErrCarrierClosed) || strings.Contains(err.Error(), service.TCPAddr().String()) {
		t.Fatalf("fatal listener cause lost or exposed: %v", err)
	}
	service.Close()
	_, again := service.Accept(ctx)
	if !errors.Is(again, net.ErrClosed) {
		t.Fatal("explicit cleanup erased fatal cause")
	}
}

func TestHTTPServicePanicAbortPrivacyAndRecovery(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	var panicFirst atomic.Bool
	panicFirst.Store(true)
	var mu sync.Mutex
	var failures []error
	var contexts []context.Context
	type invocationKey struct{}
	service, err := NewHTTPService(t.Context(), ServiceConfig{Carrier: testCarrierConfig(2), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) {
		if panicFirst.Swap(false) {
			panic("PRIVATE_PEER_PAYLOAD")
		}
		return testCarrierIdentity(), nil
	}}, OnFailure: func(ctx context.Context, err error) {
		mu.Lock()
		failures = append(failures, err)
		contexts = append(contexts, ctx)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	borrowed, cancel := context.WithTimeout(context.WithValue(t.Context(), invocationKey{}, "invocation"), 10*time.Millisecond)
	if _, err := service.Accept(borrowed); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("initial accept cancellation failed")
	}
	cancel()
	clientTLS.NextProtos = []string{"h2"}
	transport := h2OnlyTransport(clientTLS)
	defer transport.CloseIdleConnections()
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	request := func() (*http.Response, *io.PipeWriter, error) {
		reader, writer := io.Pipe()
		req, _ := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, reader)
		response, err := transport.RoundTrip(req)
		return response, writer, err
	}
	response, writer, err := request()
	writer.Close()
	if response != nil {
		response.Body.Close()
	}
	if err == nil {
		t.Fatal("panic returned a successful carrier response")
	}
	response, writer, err = request()
	if err != nil {
		writer.Close()
		t.Fatal(err)
	}
	defer writer.Close()
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("healthy carrier did not recover after peer panic")
	}
	server, err := service.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	// Explicit AbortHandler and formatted private diagnostics have separate owners.
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Error("abort semantics changed")
			}
		}()
		service.safeHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).ServeHTTP(nil, nil)
	}()
	if n, err := (carrierHTTPDiagnosticWriter{service}).Write([]byte("PRIVATE_IP PRIVATE_ERROR")); err != nil || n == 0 {
		t.Fatal("diagnostic writer contract changed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(failures) != 2 || failures[0] != ErrCarrierHTTPPanic || failures[1] != ErrCarrierHTTPServer {
		t.Fatalf("duplicate/unsafe HTTP failure owners: %v", failures)
	}
	for index, failure := range failures {
		if strings.Contains(failure.Error(), "PRIVATE") || contexts[index].Value(invocationKey{}) != "invocation" {
			t.Fatal("private panic content retained or borrowed context lost")
		}
	}
}

// An edge holds every machine's carriers at once and counts none of them against a limit: capacity is watched
// by resource alerts, not a carrier cap (prod 2026-10-23: a cap sized by the accept queue depth, 16, refused
// the 17th carrier with 503 and new machines could not connect or serve temporary tunnels).
func TestHTTPServiceHoldsMoreCarriersThanItsQueueDepth(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	identity := testCarrierIdentity()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// The test's clients never read their carriers, so a frequent keepalive would fill each HTTP/2
	// window, hit the write limit and close the carrier, freeing its slot before the extra dial
	// (flaky under load). The carriers must stay held: keepalives here are rare.
	carrier := testCarrierConfig(2)
	carrier.KeepAliveInterval = time.Hour
	// StreamOpenLimit also bounds each TLS handshake and request header here: the production value, not 1 s.
	carrier.StreamOpenLimit = defaultOpenLimit
	config := ServiceConfig{Carrier: carrier,
		TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return identity, nil }}}
	service, err := NewHTTPService(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	go func() {
		for {
			if _, err := service.Accept(ctx); err != nil {
				return
			}
		}
	}()
	connect := func() int {
		t.Helper()
		tlsConfig := clientTLS.Clone()
		tlsConfig.NextProtos = []string{"h2"}
		transport := h2OnlyTransport(tlsConfig)
		t.Cleanup(transport.CloseIdleConnections)
		body, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close() })
		request, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, body)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		return response.StatusCode
	}
	for i := 0; i < 7; i++ {
		if status := connect(); status != http.StatusOK {
			t.Fatalf("carrier %d (queue depth %d) = %d", i+1, config.Carrier.QueueDepth, status)
		}
	}
}

// A live carrier is closed once no admission names its machine key (the machine was removed), not left idle until
// an edge handover cuts it and its redial is refused there (gated edge deploy 2026-11-12 22:06Z). A miss that still
// knows the key (here: no live admission, as during a control outage) keeps it.
func TestHTTPServiceClosesACarrierWhoseMachineKeyIsNoLongerAdmitted(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	identity := testCarrierIdentity()
	var refusal atomic.Int32 // 0: admitted
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	service, err := NewHTTPService(ctx, ServiceConfig{RebindInterval: 20 * time.Millisecond, Carrier: testCarrierConfig(1), TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) {
		if r := refusal.Load(); r != 0 {
			return Identity{}, carrierFailure{sentinel: ErrDurableAdmissionMissing, cause: CarrierRefusal(r)}
		}
		return identity, nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	clientTLS.NextProtos = []string{"h2"}
	transport := h2OnlyTransport(clientTLS)
	defer transport.CloseIdleConnections()
	reader, writer := io.Pipe()
	defer writer.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, reader)
	response, err := transport.RoundTrip(req)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v", err)
	}
	defer response.Body.Close()
	server, err := service.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client, err := newTestClient(ctx, &testHTTPLink{Reader: response.Body, Writer: writer}, testCarrierConfig(1))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	refusal.Store(int32(RefusalNoLiveAdmission))
	select {
	case <-server.Done():
		t.Fatal("a carrier whose machine key is still known was closed")
	case <-time.After(3 * time.Second): // well past the carrier's keepalive
	}
	refusal.Store(int32(RefusalUnknownMachine))
	select {
	case <-server.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a carrier whose machine key no admission names stayed open")
	}
}
