package edgehttp

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

const carrierOK = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

// exchangeFixture is one tunnel served by two carriers of its machine. Every stream's request is read and handed to
// behave with its number, counted from 1 across both carriers.
type exchangeFixture struct {
	gateway *Policy
	servers []*datacarrier.Server
	streams atomic.Int32
	offline atomic.Bool
}

func newExchangeFixture(t *testing.T, temporary bool, behave func(n int32, stream io.Writer)) *exchangeFixture {
	t.Helper()
	f := &exchangeFixture{}
	identity := testEdgeLeaseIdentity(1, 1)
	first, firstClient := testEdgeLeaseCarrierPair(t, identity)
	carriers, routes, rule := temporaryTunnel(t, first, "app.tunnels.example.test", "public", func(r *route.RouteRule) { r.Temporary = temporary })
	other := testEdgeLeaseIdentity(1, 2)
	other.SessionID = "session_02"
	second, secondClient := testEdgeLeaseCarrierPair(t, other)
	if err := carriers.AttachReplica(second, "key", "thumb", replicaState(rule, other.Generation, rule.AssignmentID, "region_02", time.Millisecond, 8)); err != nil {
		t.Fatal(err)
	}
	f.servers = []*datacarrier.Server{first, second}
	for _, client := range []*testCarrierClient{firstClient, secondClient} {
		go func() {
			for {
				stream, _, err := client.AcceptStream(context.Background())
				if err != nil {
					return
				}
				go func() {
					defer stream.Close()
					if _, err := http.ReadRequest(bufio.NewReader(stream)); err != nil {
						return
					}
					behave(f.streams.Add(1), stream)
				}()
			}
		}()
	}
	transport, err := NewDataCarrierRouteTransport(DataCarrierRouteTransportConfig{Registry: carriers, ResponseHeaderTimeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	f.gateway, err = NewGatewayWithTransports(Config{TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: routes,
		TunnelOffline: func(string) bool { return f.offline.Load() }}, "127.0.0.1:1", transport)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *exchangeFixture) serve(method, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, "https://app.tunnels.example.test/", reader)
	response := httptest.NewRecorder()
	f.gateway.ServeHTTP(response, request)
	return response
}

func TestCarrierExchangeFailures(t *testing.T) {
	// The first stream breaks before any answer; a later one answers.
	breakFirst := func(n int32, stream io.Writer) {
		if n > 1 {
			_, _ = io.WriteString(stream, carrierOK)
		}
	}
	for name, temporary := range map[string]bool{"temporary": true, "lasting": false} {
		t.Run(name, func(t *testing.T) {
			expect := func(t *testing.T, got *httptest.ResponseRecorder, f *exchangeFixture, status int, edgeError string, streams int32) {
				t.Helper()
				if got.Code != status || got.Header().Get("X-Paperboat-Error") != edgeError || f.streams.Load() != streams {
					t.Fatalf("%d %q after %d streams, want %d %q after %d", got.Code, got.Header().Get("X-Paperboat-Error"), f.streams.Load(), status, edgeError, streams)
				}
			}
			t.Run("a GET is answered by the next carrier", func(t *testing.T) {
				f := newExchangeFixture(t, temporary, breakFirst)
				expect(t, f.serve(http.MethodGet, ""), f, http.StatusOK, "", 2)
			})
			t.Run("a POST is not repeated", func(t *testing.T) {
				f := newExchangeFixture(t, temporary, breakFirst)
				expect(t, f.serve(http.MethodPost, "x"), f, http.StatusBadGateway, "upstream_unavailable", 1)
			})
			t.Run("a broken answer is not repeated", func(t *testing.T) {
				f := newExchangeFixture(t, temporary, func(_ int32, stream io.Writer) { _, _ = io.WriteString(stream, "not http\r\n\r\n") })
				got := f.serve(http.MethodGet, "")
				if got.Code != http.StatusBadGateway || f.streams.Load() != 1 {
					t.Fatalf("%d after %d streams, want one 502", got.Code, f.streams.Load())
				}
			})
			// Just over the limit and far over it: neither may be asked again.
			for size, extra := range map[string]int{"just over": 0, "far over": runtimeRouteMaxResponseHeader} {
				t.Run("an answer with a header "+size+" the limit is not repeated", func(t *testing.T) {
					huge := "HTTP/1.1 200 OK\r\nX-Big: " + strings.Repeat("a", runtimeRouteMaxResponseHeader+extra) + "\r\n\r\n"
					f := newExchangeFixture(t, temporary, func(_ int32, stream io.Writer) { _, _ = io.WriteString(stream, huge) })
					got := f.serve(http.MethodGet, "")
					if got.Code != http.StatusBadGateway || f.streams.Load() != 1 {
						t.Fatalf("%d after %d streams, want one 502", got.Code, f.streams.Load())
					}
				})
			}
			t.Run("no first byte within the limit", func(t *testing.T) {
				release := make(chan struct{})
				t.Cleanup(func() { close(release) })
				f := newExchangeFixture(t, temporary, func(int32, io.Writer) { <-release })
				expect(t, f.serve(http.MethodGet, ""), f, http.StatusGatewayTimeout, "origin_timeout", 1)
			})
			for offline, edgeError := range map[bool]string{false: "tunnel_reconnecting", true: "tunnel_owner_offline"} {
				t.Run(edgeError, func(t *testing.T) {
					f := newExchangeFixture(t, temporary, breakFirst)
					f.offline.Store(offline)
					for _, server := range f.servers {
						_ = server.Close()
						<-server.Done()
					}
					got := f.serve(http.MethodGet, "")
					expect(t, got, f, http.StatusServiceUnavailable, edgeError, 0)
					if got.Header().Get("Retry-After") == "" {
						t.Fatal("no Retry-After")
					}
				})
			}
		})
	}
}
