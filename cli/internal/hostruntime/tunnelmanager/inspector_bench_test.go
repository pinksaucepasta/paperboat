package tunnelmanager

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
)

// BenchmarkInspectorForwarding is what capture costs a tunnel: requests through the forwarder over loopback TCP with
// capture off, on, on with bodies, and on with bodies while a viewer's page reads the list (four times as often as the
// console does).
func BenchmarkInspectorForwarding(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"2KB", 2 << 10}, {"16MB", 16 << 20}} {
		payload := make([]byte, size.bytes)
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) }))
		for _, mode := range []string{"off", "requests", "bodies", "bodies-open-page"} {
			b.Run(size.name+"/"+mode, func(b *testing.B) {
				bodies := mode == "bodies" || mode == "bodies-open-page"
				store := inspector.NewStore()
				if err := store.SetPolicy("route_01", inspector.ResourcePolicy{Enabled: mode != "off", CaptureRequestBody: bodies, CaptureResponseBody: bodies, CaptureRaw: bodies}); err != nil {
					b.Fatal(err)
				}
				transport := &OriginHTTPTransport{}
				defer transport.CloseIdleConnections()
				forwarder := OriginStreamForwarder{Transport: transport, Inspector: store}
				route := inspectorTestRoute(origin.Listener.Addr().String())
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					b.Fatal(err)
				}
				defer listener.Close()
				go func() {
					for {
						conn, err := listener.Accept()
						if err != nil {
							return
						}
						go func() {
							defer conn.Close()
							_ = forwarder.serveHTTP(context.Background(), conn, route, transport)
						}()
					}
				}()
				if mode == "bodies-open-page" {
					stop := make(chan struct{})
					defer close(stop)
					go func() {
						cursor := ""
						for {
							select {
							case <-stop:
								return
							case <-time.After(250 * time.Millisecond):
							}
							page, err := store.List(context.Background(), inspectorTestCredential("route_01"), cursor, inspector.RetrievalMaxRecords)
							cursor = ""
							if err == nil && len(page.Records) > 0 {
								cursor = page.Records[len(page.Records)-1].ID
							}
						}
					}()
				}
				b.SetBytes(int64(size.bytes))
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						conn, err := net.Dial("tcp", listener.Addr().String())
						if err != nil {
							b.Error(err)
							return
						}
						_, _ = io.WriteString(conn, "GET /file HTTP/1.1\r\nHost: public.example.test\r\nAccept: */*\r\n\r\n")
						response, err := http.ReadResponse(bufio.NewReader(conn), nil)
						if err != nil {
							b.Error(err)
							return
						}
						if n, err := io.Copy(io.Discard, response.Body); err != nil || n != int64(size.bytes) {
							b.Errorf("read %d bytes: %v", n, err)
						}
						_ = conn.Close()
					}
				})
			})
		}
		origin.Close()
	}
}
