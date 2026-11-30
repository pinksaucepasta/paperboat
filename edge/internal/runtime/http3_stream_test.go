package runtime

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// The HTTP/3 gateway behind the access wrapper: each flushed chunk leaves while its handler is still running.
func TestHTTP3GatewayStreamsWhileTheHandlerRuns(t *testing.T) {
	release := make(chan struct{})
	server, err := NewHTTP3Server("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the HTTP/3 writer lost Flush")
			return
		}
		for _, chunk := range []string{"first\n", "second\n"} {
			_, _ = io.WriteString(w, chunk)
			flusher.Flush()
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				t.Error("the client never read " + chunk)
				return
			}
		}
	}), &tls.Config{Certificates: []tls.Certificate{gatewayCertificate(t)}}, 4096)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := server.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Shutdown(context.Background()) }()
	target := server.packet.LocalAddr().(*net.UDPAddr)
	transport := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{http3.NextProtoH3}},
		Dial: func(ctx context.Context, _ string, tlsConfig *tls.Config, config *quic.Config) (*quic.Conn, error) {
			return quic.DialAddr(ctx, target.String(), tlsConfig, config)
		}}
	defer transport.Close()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gateway.example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body := bufio.NewReader(response.Body)
	for _, want := range []string{"first\n", "second\n"} {
		if got, err := body.ReadString('\n'); err != nil || got != want {
			t.Fatalf("read %q, %v; want %q", got, err, want)
		}
		release <- struct{}{}
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		t.Fatal(err)
	}
}
