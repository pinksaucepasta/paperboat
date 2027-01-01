package edgehttp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
)

// uploadGateway serves upload.customer.test through a durable carrier; origin answers every request on the machine's side.
// limits is what the server sent this edge, nil for nothing yet.
func uploadGateway(t *testing.T, limits *edgelimits.IngressLimits, origin http.HandlerFunc) *httptest.Server {
	t.Helper()
	identity := replicaIdentity("host_pinned", "connector_pinned", "session_pinned", 3)
	carrier, connector := testEdgeLeaseCarrierPair(t, identity)
	rule := replicaRule()
	rule.Generation = 1
	rule.Target = rule.RouteID
	rule.Protocol = "http"
	rule.Hostname = "upload.customer.test"
	rule.MatchType = route.MatchExact
	rule.PathPrefix = "/"
	rule.AccessMode = "public"
	rule.ObservedState = "ready"
	rule.Node = "edge_01"
	rule.EdgeProcessEpoch = "epoch_0001"
	rule.EdgeFailureDomain = "region_01"
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.Close() })
	if err := registry.AttachReplica(carrier, "key", "thumb", replicaState(rule, 3, rule.AssignmentID, "region_01", time.Millisecond, 2)); err != nil {
		t.Fatal(err)
	}
	transport, err := NewDataCarrierRouteTransport(DataCarrierRouteTransportConfig{Registry: registry, StreamOpenTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	routes := route.NewRegistry()
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	if limits != nil {
		if err := registry.SetIngressLimits(*limits); err != nil {
			t.Fatal(err)
		}
	}
	policy, err := NewGatewayWithTransports(Config{TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 16 << 10, MaxRequestBytes: registry.MaxRequestBytes, Routes: routes}, "127.0.0.1:1", transport)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(policy)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	go func() {
		for {
			stream, _, err := connector.AcceptStream(t.Context())
			if err != nil {
				return
			}
			go func() { _ = serveTestHTTPStream(t.Context(), stream, origin, 16<<10, 5*time.Second) }()
		}
	}()
	return server
}

// upload posts size bytes that are never held at once, chunked without a Content-Length.
func upload(t *testing.T, server *httptest.Server, http2, chunked bool, size int64) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, server.URL+"/upload", io.LimitReader(zeros{}, size))
	if err != nil {
		t.Fatal(err)
	}
	if request.Host = "upload.customer.test"; !chunked {
		request.ContentLength = size
	}
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.NextProtos = nil // the server client's own list offers HTTP/2 first
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(!http2)
	transport.Protocols.SetHTTP2(http2)
	t.Cleanup(transport.CloseIdleConnections)
	response, err := (&http.Client{Transport: transport, Timeout: 2 * time.Minute}).Do(request)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	t.Cleanup(func() { response.Body.Close() })
	if (response.ProtoMajor == 2) != http2 {
		t.Fatalf("upload went over %s", response.Proto)
	}
	return response
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// countingOrigin answers with the number of body bytes it got.
func countingOrigin(w http.ResponseWriter, r *http.Request) {
	n, err := io.Copy(io.Discard, r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, _ = io.WriteString(w, strconv.FormatInt(n, 10))
}

// One request may be as large as the server's limit for Paperboat's edges and not a byte larger. The zero set, which a
// workspace's own edge gets, and a server without plans (MaxRequestBytes 0) limit nothing.
func TestUploadSizeLimit(t *testing.T) {
	const limit = 1_000_000
	ours := edgelimits.Default()
	ours.MaxRequestBytes = limit
	selfHosted := edgelimits.Default()
	selfHosted.MaxRequestBytes = 0
	for name, test := range map[string]struct {
		limits *edgelimits.IngressLimits
		size   int64
		want   int
	}{
		"at the limit":             {&ours, limit, http.StatusOK},
		"one byte over":            {&ours, limit + 1, http.StatusRequestEntityTooLarge},
		"own edge":                 {&edgelimits.IngressLimits{}, 3 * limit, http.StatusOK},
		"self-hosted installation": {&selfHosted, 3 * limit, http.StatusOK},
		"before the first answer":  {nil, 3 * limit, http.StatusOK},
	} {
		for _, http2 := range []bool{false, true} {
			for _, chunked := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/http2=%t/chunked=%t", name, http2, chunked), func(t *testing.T) {
					var reached atomic.Bool
					server := uploadGateway(t, test.limits, func(w http.ResponseWriter, r *http.Request) { reached.Store(true); countingOrigin(w, r) })
					response := upload(t, server, http2, chunked, test.size)
					body, _ := io.ReadAll(response.Body)
					if response.StatusCode != test.want {
						t.Fatalf("status = %d, want %d: %s", response.StatusCode, test.want, body)
					}
					if test.want == http.StatusOK {
						if string(body) != strconv.FormatInt(test.size, 10) {
							t.Fatalf("the app got %s bytes of %d", body, test.size)
						}
						return
					}
					if response.Header.Get("X-Paperboat-Error") != "request_body_too_large" || !strings.Contains(string(body), "0.001 GB") || !strings.Contains(string(body), "your own edge") {
						t.Fatalf("refusal %q: %s", response.Header.Get("X-Paperboat-Error"), body)
					}
					if !chunked && reached.Load() {
						t.Fatal("a declared size over the limit reached the app")
					}
				})
			}
		}
	}
}

// Uploads are streamed: the edge never holds more than its flow-control windows of one.
func TestLargeUploadsKeepMemoryFlat(t *testing.T) {
	const size = 160 << 20
	server := uploadGateway(t, nil, countingOrigin)
	for _, http2 := range []bool{false, true} {
		for _, chunked := range []bool{false, true} {
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			before, peak := stats.HeapAlloc, make(chan uint64, 1)
			done := make(chan struct{})
			go func() {
				highest := uint64(0)
				for {
					runtime.ReadMemStats(&stats)
					highest = max(highest, stats.HeapAlloc)
					select {
					case <-done:
						peak <- highest
						return
					case <-time.After(20 * time.Millisecond):
					}
				}
			}()
			response := upload(t, server, http2, chunked, size)
			body, _ := io.ReadAll(response.Body)
			close(done)
			grown := int64(<-peak) - int64(before)
			if response.StatusCode != http.StatusOK || string(body) != strconv.Itoa(size) {
				t.Fatalf("http2=%t chunked=%t: %d %s", http2, chunked, response.StatusCode, body)
			}
			if grown > 48<<20 {
				t.Errorf("http2=%t chunked=%t: the heap grew by %d MiB for a %d MiB upload", http2, chunked, grown>>20, size>>20)
			}
		}
	}
}

// A large upload through the durable tunnel path must reach a slow connector
// intact: the edge must not end the stream while the origin is still reading.
func TestDurableTunnelCarriesALargeSlowUpload(t *testing.T) {
	const size = 16 << 20
	server := uploadGateway(t, nil, func(w http.ResponseWriter, r *http.Request) {
		r.Body = io.NopCloser(slowReader{r.Body})
		countingOrigin(w, r)
	})
	response := upload(t, server, true, false, size)
	if body, _ := io.ReadAll(response.Body); response.StatusCode != http.StatusOK || string(body) != strconv.Itoa(size) {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
}

// slowReader reads at about 16 MB/s.
type slowReader struct{ io.Reader }

func (r slowReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	time.Sleep(time.Duration(n) * 60 * time.Nanosecond)
	return n, err
}
