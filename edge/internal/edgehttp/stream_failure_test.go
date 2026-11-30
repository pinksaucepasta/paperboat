package edgehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type failureLineBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *failureLineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

// captureStreamFailureLines gives the test its own limiter and returns the failed-stream lines written so far.
func captureStreamFailureLines(t *testing.T) func() []map[string]any {
	t.Helper()
	previous := streamFailures
	streamFailures = reporting.NewStreamFailureLog()
	output := &failureLineBuffer{}
	restore := edgetelemetry.CaptureLog(output)
	t.Cleanup(func() { restore(); streamFailures = previous })
	return func() []map[string]any {
		output.mu.Lock()
		defer output.mu.Unlock()
		var lines []map[string]any
		for _, raw := range strings.Split(output.buffer.String(), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == reporting.StreamFailedMessage {
				if strings.Contains(raw, "secret") {
					t.Fatalf("line carries request detail: %s", raw)
				}
				lines = append(lines, line)
			}
		}
		return lines
	}
}

func oneStreamFailure(t *testing.T, lines []map[string]any, want map[string]any) {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("failed-stream lines = %d, want 1: %v", len(lines), lines)
	}
	if lines[0]["level"] != "WARN" {
		t.Fatalf("level = %v", lines[0]["level"])
	}
	for key, value := range want {
		if lines[0][key] != value {
			t.Fatalf("%s = %v, want %v (line %v)", key, lines[0][key], value, lines[0])
		}
	}
}

// visitorChain is the production nesting: the inbound handler, the route match, then the carrier round trip.
func visitorChain(t *testing.T, transport http.RoundTripper) http.Handler {
	inbound, _, _ := newTestRequestTelemetry(t)
	carrier, _, _ := newTestRequestTelemetry(t)
	origin, err := url.Parse("http://origin.invalid")
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = carrier.RoundTripper(transport)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) }
	return inbound.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setVisitorRoute(r.Context(), "route_visitor", "tunnel_https_wss")
		proxy.ServeHTTP(w, r)
	}))
}

func serveVisitor(t *testing.T, handler http.Handler) (status int, body []byte, err error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close() // waits for the handler, so every line is written
	response, err := server.Client().Get(server.URL + "/private?token=secret")
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err = io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func originResponse(status int, body io.Reader) http.RoundTripper {
	return telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: make(http.Header), ContentLength: -1, Body: io.NopCloser(body), Request: request}, nil
	})
}

func TestFailedVisitorRequestIsLoggedOnceWithItsReason(t *testing.T) {
	lines := captureStreamFailureLines(t)
	status, _, err := serveVisitor(t, visitorChain(t, telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect secret", Err: syscall.ECONNREFUSED}}
	})))
	if err != nil || status != http.StatusBadGateway {
		t.Fatalf("status=%d err=%v", status, err)
	}
	oneStreamFailure(t, lines(), map[string]any{"stream": "visitor_http", "route_id": "route_visitor", "reason": "refused", "route_kind": "tunnel_https_wss"})
}

type cutBody struct{ sent bool }

func (b *cutBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	return 0, io.ErrUnexpectedEOF
}

func TestResponseCutAfterItStartedIsLoggedOnce(t *testing.T) {
	lines := captureStreamFailureLines(t)
	if _, _, err := serveVisitor(t, visitorChain(t, originResponse(http.StatusOK, &cutBody{}))); err == nil {
		t.Fatal("the visitor received a complete response")
	}
	oneStreamFailure(t, lines(), map[string]any{"stream": "visitor_http", "route_id": "route_visitor", "reason": "unexpected_eof", "bytes_out": float64(len("partial")), "status": float64(200)})
}

func TestAbortedResponseWithoutACarrierRoundTripIsLogged(t *testing.T) {
	lines := captureStreamFailureLines(t)
	inbound, _, _ := newTestRequestTelemetry(t)
	_, _, err := serveVisitor(t, inbound.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})))
	if err == nil {
		t.Fatal("the visitor received a complete response")
	}
	oneStreamFailure(t, lines(), map[string]any{"reason": "response_aborted", "bytes_out": float64(len("partial"))})
}

func TestEdgeErrorPageNamesItsCode(t *testing.T) {
	lines := captureStreamFailureLines(t)
	inbound, _, _ := newTestRequestTelemetry(t)
	status, _, err := serveVisitor(t, inbound.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Paperboat-Error", "preview_owner_offline")
		w.WriteHeader(http.StatusServiceUnavailable)
	})))
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("status=%d err=%v", status, err)
	}
	oneStreamFailure(t, lines(), map[string]any{"reason": "status_503", "edge_error": "preview_owner_offline", "status": float64(503)})
}

func TestCleanAndRefusedVisitorRequestsLogNoFailure(t *testing.T) {
	lines := captureStreamFailureLines(t)
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		got, _, err := serveVisitor(t, visitorChain(t, originResponse(status, strings.NewReader("body"))))
		if err != nil || got != status {
			t.Fatalf("status=%d err=%v", got, err)
		}
	}
	// A visitor that leaves cancels the request.
	carrier, _, _ := newTestRequestTelemetry(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request := httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil).WithContext(ctx)
	_, _ = carrier.RoundTripper(telemetryRoundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() })).RoundTrip(request)
	if got := lines(); len(got) != 0 {
		t.Fatalf("clean ends logged: %v", got)
	}
}

func TestUpgradedConnectionsOwnCloseIsNotAFailure(t *testing.T) {
	lines := captureStreamFailureLines(t)
	carrier, _, _ := newTestRequestTelemetry(t)
	lifecycle := carrier.startRequest(t.Context(), carrier.infoFor(t.Context()), "websocket", true)
	lifecycle.finishWith(&net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed})
	if got := lines(); len(got) != 0 {
		t.Fatalf("own close logged: %v", got)
	}
}

func TestPublicTCPFailureClassification(t *testing.T) {
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		ctx    context.Context
		err    error
		failed bool
		reason string
	}{
		{t.Context(), nil, false, ""},
		{t.Context(), io.EOF, false, ""},
		{t.Context(), &net.OpError{Op: "close", Err: syscall.ENOTCONN}, false, ""},
		{t.Context(), ErrAddressRestricted, false, ""},
		{stopped, context.Canceled, false, ""},
		{t.Context(), &net.OpError{Op: "read", Err: syscall.ECONNRESET}, true, "connection_reset"},
		{t.Context(), ErrDataCarrierRouteUnavailable, true, "route_unavailable"},
		{t.Context(), connectorprotocol.ErrIngressDenied, true, "ingress_denied"},
		{t.Context(), context.DeadlineExceeded, true, "timeout"},
	} {
		if got := publicTCPFailed(c.ctx, c.err); got != c.failed {
			t.Fatalf("publicTCPFailed(%v) = %v", c.err, got)
		}
		if c.failed {
			if got := visitorFailureReason(c.ctx, c.err, 0); got != c.reason {
				t.Fatalf("reason(%v) = %q, want %q", c.err, got, c.reason)
			}
		}
	}
}

func TestRefusedPublicTCPStreamIsLoggedOnce(t *testing.T) {
	lines := captureStreamFailureLines(t)
	registry := &DataCarrierRouteRegistry{}
	local, remote := net.Pipe()
	defer remote.Close()
	err := registry.ForwardPublicTCP(t.Context(), local, connectorprotocol.IngressDecision{Binding: connectorprotocol.IngressBinding{RouteID: "route_tcp"}}, nil)
	if err == nil {
		t.Fatal("an invalid decision was forwarded")
	}
	oneStreamFailure(t, lines(), map[string]any{"stream": "visitor_tcp", "route_id": "route_tcp"})
}
