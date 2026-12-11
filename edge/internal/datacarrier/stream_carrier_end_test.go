package datacarrier

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/quicend"
	quic "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// A durable visitor stream (opened with the request's lifetime, as DataCarrierRouteTransport does) must end
// when its carrier ends, on every carrier kind, even when the machine stopped reading: the HTTP link's Close
// waited forever for the stalled carrier write, so the yamux session never reset its streams and the
// visitor's read hung after Done.
func TestStreamEndsWithItsCarrier(t *testing.T) {
	for _, kind := range []string{"quic", "h2", "h3"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			carrier := testStalledCarrier(t, ctx, kind)
			stream, err := carrier.OpenStreamWithLifetime(ctx, ctx, testStreamOpen("route-a", "visitor"))
			if err != nil {
				t.Fatalf("open stream: %v", err)
			}
			// More than the machine's windows: the carrier's link write stalls once the machine stops reading.
			go func() { _, _ = stream.Write(make([]byte, 4<<20)) }()
			read := make(chan error, 1)
			go func() { _, err := stream.Read(make([]byte, 1)); read <- err }()
			time.Sleep(500 * time.Millisecond) // let the write reach the stalled link
			closed := make(chan struct{})
			go func() { _ = carrier.Close(); close(closed) }()
			for name, done := range map[string]<-chan struct{}{"carrier close": closed, "carrier done": carrier.Done()} {
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s did not finish within 5 s of the carrier ending", name)
				}
			}
			select {
			case err := <-read:
				if err == nil {
					t.Fatal("the visitor read returned no error after its carrier ended")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the visitor read hung after its carrier ended")
			}
		})
	}
}

// testStalledCarrier attaches a real carrier of kind with small machine-side receive windows. The HTTP kinds' machine
// stops reading after one ping, as a frozen machine does; the native QUIC machine never accepts the stream.
func testStalledCarrier(t *testing.T, ctx context.Context, kind string) *Server {
	t.Helper()
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	config := testCarrierConfig(4)
	config.KeepAliveInterval = DefaultConfig().KeepAliveInterval // no keepalive may end the carrier first
	config.ConnectionWriteLimit = 30 * time.Second
	endpoint := EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return config.Identity, nil }}
	small := uint64(64 << 10)
	if kind == "quic" {
		listener, err := ListenQUIC(ctx, endpoint, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		client, err := quic.DialAddr(ctx, listener.Addr().String(), clientTLS, &quic.Config{InitialStreamReceiveWindow: small, MaxStreamReceiveWindow: small})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.CloseWithError(0, "test finished") })
		carrier, err := listener.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return carrier
	}
	service := ServiceConfig{Carrier: config}
	var roundTripper http.RoundTripper
	var address string
	if kind == "h2" {
		service.TCP = &endpoint
		clientTLS.NextProtos = []string{"h2"}
		transport := h2OnlyTransport(clientTLS)
		transport.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: int(small)}
		t.Cleanup(transport.CloseIdleConnections)
		roundTripper = transport
	} else {
		service.QUIC = &endpoint
		clientTLS.NextProtos = []string{"h3"}
		transport := &http3.Transport{TLSClientConfig: clientTLS, QUICConfig: &quic.Config{InitialStreamReceiveWindow: small, MaxStreamReceiveWindow: small}}
		t.Cleanup(func() { _ = transport.Close() })
		roundTripper = transport
	}
	httpService, err := NewHTTPService(ctx, service)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = httpService.Close() })
	if kind == "h2" {
		address = httpService.TCPAddr().String()
	} else {
		address = httpService.QUICAddr().String()
	}
	bodyReader, bodyWriter := io.Pipe()
	t.Cleanup(func() { _ = bodyWriter.Close() })
	request, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+address+httpCarrierPath, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	response, err := roundTripper.RoundTrip(request)
	if err != nil {
		t.Fatalf("CONNECT: %v", err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	frozen := &freezableReader{reader: response.Body, thaw: make(chan struct{})}
	client, err := NewClient(ctx, &testHTTPLink{Reader: frozen, Writer: bodyWriter}, config)
	if err != nil {
		t.Fatalf("new yamux client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	t.Cleanup(frozen.unfreeze) // before the client's Close, whose teardown waits for its read
	carrier, err := httpService.Accept(ctx)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	frozen.freeze()
	return carrier
}

// freezableReader stops returning data once frozen, until unfrozen.
type freezableReader struct {
	reader io.Reader
	mu     sync.Mutex
	frozen bool
	thaw   chan struct{}
	once   sync.Once
}

func (r *freezableReader) freeze()   { r.mu.Lock(); r.frozen = true; r.mu.Unlock() }
func (r *freezableReader) unfreeze() { r.once.Do(func() { close(r.thaw) }) }
func (r *freezableReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	frozen := r.frozen
	r.mu.Unlock()
	if frozen {
		<-r.thaw
	}
	return r.reader.Read(p)
}

// Close must not wait for a write stalled on flow control: it holds writeMu until the peer reads again.
func TestHTTPServerLinkCloseFailsAStalledWrite(t *testing.T) {
	var noQUIC context.Context // no QUIC connection under this link
	writer := &stalledResponseWriter{header: http.Header{}, entered: make(chan struct{}), deadline: make(chan struct{})}
	link := &httpServerLink{body: io.NopCloser(strings.NewReader("")), writer: writer, flush: writer, ctx: t.Context(), done: make(chan struct{}), end: quicend.NewLink(noQUIC, nil)}
	wrote := make(chan error, 1)
	go func() { _, err := link.Write([]byte("frame")); wrote <- err }()
	<-writer.entered
	closed := make(chan struct{})
	go func() { _ = link.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung behind a stalled write")
	}
	if err := <-wrote; err == nil {
		t.Fatal("the stalled write returned no error")
	}
	if _, err := link.Write([]byte("late")); err == nil {
		t.Fatal("a write after Close succeeded")
	}
}

// stalledResponseWriter blocks Write until a write deadline is set, as HTTP/2 and HTTP/3 flow control do.
type stalledResponseWriter struct {
	header   http.Header
	entered  chan struct{}
	deadline chan struct{}
	once     sync.Once
}

func (w *stalledResponseWriter) Header() http.Header { return w.header }
func (w *stalledResponseWriter) WriteHeader(int)     {}
func (w *stalledResponseWriter) Flush()              {}
func (w *stalledResponseWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.deadline
	return 0, context.DeadlineExceeded
}
func (w *stalledResponseWriter) SetWriteDeadline(time.Time) error {
	w.once.Do(func() { close(w.deadline) })
	return nil
}
