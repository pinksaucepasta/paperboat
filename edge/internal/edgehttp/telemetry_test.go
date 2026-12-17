package edgehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
)

type telemetryRoundTripFunc func(*http.Request) (*http.Response, error)

func (f telemetryRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newTestRequestTelemetry(t *testing.T) (*RequestTelemetry, *sharedmetrics.Metrics, *sharedtelemetry.EventLog) {
	t.Helper()
	metrics := edgetelemetry.NewMetrics()
	events, err := sharedtelemetry.NewEventLogWithQueue(128, 128)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	producer, err := NewRequestTelemetry(RequestTelemetryConfig{
		Metrics: metrics,
		Events:  events,
		Clock:   func() time.Time { return time.Date(2026, 8, 31, 1, 2, 3, 0, time.UTC) },
		Info: RequestInfo{
			IDs:           sharedtelemetry.SafeIDs{TunnelID: "tunnel_1", RouteID: "route_1", ConnectorID: "connector_1"},
			Generations:   sharedtelemetry.Generations{Route: 4, Connector: 2},
			CorrelationID: "corr_edge_test_1",
			RouteKind:     "tunnel_https_wss",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return producer, metrics, events
}

func TestRequestTelemetryRoundTripCountsStreamingBytesAndTerminalOnce(t *testing.T) {
	producer, metrics, events := newTestRequestTelemetry(t)
	transport := producer.RoundTripper(telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if _, err := io.Copy(io.Discard, request.Body); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			ProtoMajor: 1,
			ProtoMinor: 1,
			Body:       io.NopCloser(strings.NewReader("origin-response")),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	}))
	request := httptest.NewRequest(http.MethodPost, "https://secret.example.test/private?token=secret-query", strings.NewReader("client-request"))
	request.Header.Set("Authorization", "Bearer secret-header")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "origin-response" {
		t.Fatalf("response body = %q", body)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}

	samples := metrics.Snapshot()
	if got := metricValue(samples, edgetelemetry.MetricTrafficBytes, "ingress"); got != uint64(len("client-request")) {
		t.Fatalf("ingress bytes = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricTrafficBytes, "egress"); got != uint64(len("origin-response")) {
		t.Fatalf("egress bytes = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "success"); got != 1 {
		t.Fatalf("route success count = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricOriginConnections, "http1", "success"); got != 1 {
		t.Fatalf("origin success count = %d", got)
	}
	eventCount := 0
	for _, event := range events.Snapshot() {
		if event.Name == requestEventCompleted {
			eventCount++
		}
		encoded, _ := json.Marshal(event)
		if bytes.Contains(encoded, []byte("secret")) {
			t.Fatalf("event leaked secret: %s", encoded)
		}
	}
	if eventCount != 1 {
		t.Fatalf("completed events = %d", eventCount)
	}
}

func TestRequestTelemetryFailureTimeoutAndUpgradeLabels(t *testing.T) {
	producer, metrics, events := newTestRequestTelemetry(t)
	timeout := timeoutError{}
	transport := producer.RoundTripper(telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, timeout
	}))
	request := httptest.NewRequest(http.MethodGet, "http://origin.invalid/", nil)
	if _, err := transport.RoundTrip(request); !errors.Is(err, timeout) {
		t.Fatalf("RoundTrip error = %v", err)
	}

	upgradeTransport := producer.RoundTripper(telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusSwitchingProtocols,
			ProtoMajor: 1,
			Body:       io.NopCloser(strings.NewReader("websocket-bytes")),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	}))
	upgrade := httptest.NewRequest(http.MethodGet, "http://origin.invalid/socket", nil)
	upgrade.Header.Set("Connection", "Upgrade")
	upgrade.Header.Set("Upgrade", "websocket")
	response, err := upgradeTransport.RoundTrip(upgrade)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(response.Body)
	_ = response.Body.Close()

	samples := metrics.Snapshot()
	if got := metricValue(samples, edgetelemetry.MetricOriginConnections, "http1", "timeout"); got != 1 {
		t.Fatalf("origin timeout count = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricOriginFailures, "http1", "timeout"); got != 1 {
		t.Fatalf("origin timeout failure count = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricProtocolUpgrades, "http1", "websocket"); got != 1 {
		t.Fatalf("upgrade count = %d", got)
	}
	if got := metricValue(samples, edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "success"); got != 1 {
		t.Fatalf("websocket route success count = %d", got)
	}
	for _, event := range events.Snapshot() {
		encoded, _ := json.Marshal(event)
		if bytes.Contains(encoded, []byte("origin.invalid")) || bytes.Contains(encoded, []byte("timeout")) && bytes.Contains(encoded, []byte("Authorization")) {
			t.Fatalf("event contains request data: %s", encoded)
		}
	}
}

func TestRequestTelemetryHandlerPreservesStatusTrailersAndCancellation(t *testing.T) {
	producer, metrics, _ := newTestRequestTelemetry(t)
	handler := producer.Handler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, err := io.ReadAll(request.Body); err != nil {
			t.Errorf("read request: %v", err)
		}
		writer.Header().Set("Trailer", "X-Stream-Trailer")
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte("handler-response"))
		writer.Header().Set("X-Stream-Trailer", "done")
	}))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "http://edge.invalid/upload", strings.NewReader("handler-request"))
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || response.Body.String() != "handler-response" {
		t.Fatalf("response = %d %q", response.Code, response.Body.String())
	}
	if response.Result().Trailer.Get("X-Stream-Trailer") != "done" {
		t.Fatalf("trailer = %q", response.Result().Trailer.Get("X-Stream-Trailer"))
	}
	if got := metricValue(metrics.Snapshot(), edgetelemetry.MetricEdgeRequests, "http", "success"); got != 1 {
		t.Fatalf("handler success count = %d", got)
	}
}

func TestRequestTelemetryCancellationClosesResponseAndRecordsOnce(t *testing.T) {
	producer, metrics, events := newTestRequestTelemetry(t)
	body := newBlockingResponseBody()
	transport := producer.RoundTripper(telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ProtoMajor: 2, Body: body, Header: make(http.Header), Request: request}, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "https://edge.invalid/grpc", nil).WithContext(ctx)
	request.Header.Set("Content-Type", "application/grpc")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	readDone := make(chan error, 1)
	go func() {
		_, readErr := response.Body.Read(make([]byte, 8))
		readDone <- readErr
	}()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("response body did not close after cancellation")
	}
	_ = response.Body.Close()
	if got := metricValue(metrics.Snapshot(), edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "canceled"); got != 1 {
		t.Fatalf("canceled route count = %d", got)
	}
	eventsForRequest := 0
	for _, event := range events.Snapshot() {
		if event.Name == requestEventCanceled {
			eventsForRequest++
		}
	}
	if eventsForRequest != 1 {
		t.Fatalf("canceled events = %d", eventsForRequest)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout secret should never be emitted" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

type blockingResponseBody struct {
	closed chan struct{}
	once   sync.Once
}

func newBlockingResponseBody() *blockingResponseBody {
	return &blockingResponseBody{closed: make(chan struct{})}
}

func (b *blockingResponseBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.ErrClosedPipe
}

func (b *blockingResponseBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func metricValue(samples []sharedmetrics.Sample, name string, labels ...string) uint64 {
	for _, sample := range samples {
		if sample.Name != name || len(sample.Labels) != len(labels) {
			continue
		}
		match := true
		for index, value := range labels {
			if sample.Labels[index].Value != value {
				match = false
				break
			}
		}
		if match {
			return sample.Value
		}
	}
	return 0
}

func TestRequestTelemetryMixedFailuresAndDeadlineRemainFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cause    error
		canceled bool
		outcome  string
	}{
		{"pure cancel", context.Canceled, true, "canceled"},
		{"refused plus cancel", errors.Join(syscall.ECONNREFUSED, context.Canceled), true, "failed"},
		{"EOF plus IO", errors.Join(io.EOF, syscall.EIO), false, "failed"},
		{"deadline plus cancel", errors.Join(context.DeadlineExceeded, context.Canceled), true, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			producer, metrics, events := newTestRequestTelemetry(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			request := httptest.NewRequest(http.MethodGet, "http://private.example.test", nil).WithContext(ctx)
			_, err := producer.RoundTripper(telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, tc.cause })).RoundTrip(request)
			if err != tc.cause {
				t.Fatal("original cause replaced")
			}
			if metricValue(metrics.Snapshot(), edgetelemetry.MetricRouteRequests, "tunnel_https_wss", tc.outcome) != 1 {
				t.Fatal("terminal outcome lost")
			}
			for _, event := range events.Snapshot() {
				if event.Name == requestEventFailed && event.Severity != sharedtelemetry.SeverityError {
					t.Fatal("failure severity lost")
				}
			}
		})
	}
}

func TestRequestTelemetryImmediateCancellationJoinsResponseCleanup(t *testing.T) {
	producer, _, _ := newTestRequestTelemetry(t)
	for range 32 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		body := newBlockingResponseBody()
		wrapped := newResponseBody(ctx, body, producer.startRequest(ctx, RequestInfo{}, "http", false))
		if err := wrapped.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-body.closed:
		case <-time.After(time.Second):
			t.Fatal("response did not close")
		}
	}
}

func TestRequestTelemetryPanicIsFailureAndPreservesAbortBoundary(t *testing.T) {
	producer, metrics, _ := newTestRequestTelemetry(t)
	func() {
		defer func() {
			if recover() != "PRIVATE_panic" {
				t.Fatal("panic contract changed")
			}
		}()
		producer.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("PRIVATE_panic") })).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://private.example.test", nil))
	}()
	if metricValue(metrics.Snapshot(), edgetelemetry.MetricEdgeRequests, "http", "failed") != 1 || metricValue(metrics.Snapshot(), edgetelemetry.MetricEdgeRequests, "http", "success") != 0 {
		t.Fatal("panic counted as success")
	}
}

type privateProxyCause struct{ calls int }

func (e *privateProxyCause) Error() string { e.calls++; return "PRIVATE origin credential" }
func (e *privateProxyCause) Unwrap() error { return syscall.EIO }

func TestProxyFailureOwnerPreservesCauseAndRecoveryWithoutFormatting(t *testing.T) {
	cause := &privateProxyCause{}
	calls := 0
	observed := 0
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "borrowed")
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.Out.URL.Scheme = "http"; pr.Out.URL.Host = "private.example.test" }, Transport: telemetryRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, cause
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("recovered")), Request: r}, nil
	})}
	configureProxyDiagnostics(proxy, func(got context.Context, err error) {
		observed++
		if got.Value(contextKey{}) != "borrowed" || !errors.Is(err, syscall.EIO) {
			t.Fatal("owner lost original cause/context")
		}
	})
	first := httptest.NewRecorder()
	proxy.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "http://public.example.test", nil).WithContext(ctx))
	if first.Code != 502 || !strings.Contains(first.Body.String(), upstreamUnavailableMessage) || first.Header().Get("X-Paperboat-Error") != "upstream_unavailable" || strings.Contains(first.Body.String(), "EIO") || observed != 1 || cause.calls != 0 {
		t.Fatalf("status=%d observed=%d formatted=%d", first.Code, observed, cause.calls)
	}
	second := httptest.NewRecorder()
	proxy.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "http://public.example.test", nil).WithContext(ctx))
	if second.Code != 200 || second.Body.String() != "recovered" || observed != 1 {
		t.Fatal("recovery duplicated failure")
	}
	proxy.ErrorHandler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://public.example.test", nil), http.ErrAbortHandler)
	if observed != 1 {
		t.Fatal("explicit abort reported")
	}
	diagnosticObserved := 0
	configureProxyDiagnostics(proxy, func(_ context.Context, err error) {
		diagnosticObserved++
		if err != errProxyHTTPDiagnostic {
			t.Fatal("raw diagnostic retained")
		}
	})
	proxy.ErrorLog.Print("PRIVATE formatted message")
	if diagnosticObserved != 1 {
		t.Fatal("diagnostic omitted")
	}
}

type writableUpgradeBody struct {
	io.Reader
	written bytes.Buffer
}

func (b *writableUpgradeBody) Write(payload []byte) (int, error) { return b.written.Write(payload) }
func (b *writableUpgradeBody) Close() error                      { return nil }

// ReverseProxy bridges an upgraded connection only when the 101 response body
// is writable, so request telemetry must not strip the origin's Write.
func TestRequestTelemetryKeepsUpgradeResponseBodyWritable(t *testing.T) {
	producer, _, _ := newTestRequestTelemetry(t)
	origin := &writableUpgradeBody{Reader: strings.NewReader("frames")}
	transport := producer.RoundTripper(telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusSwitchingProtocols, ProtoMajor: 1, Body: origin, Header: make(http.Header), Request: request}, nil
	}))
	upgrade := httptest.NewRequest(http.MethodGet, "http://origin.invalid/socket", nil)
	upgrade.Header.Set("Connection", "Upgrade")
	upgrade.Header.Set("Upgrade", "websocket")
	response, err := transport.RoundTrip(upgrade)
	if err != nil {
		t.Fatal(err)
	}
	writer, ok := response.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatal("telemetry wrapped the 101 body without Write: ReverseProxy answers 502")
	}
	if _, err := writer.Write([]byte("client-frame")); err != nil || origin.written.String() != "client-frame" {
		t.Fatalf("write did not reach the origin: %q err=%v", origin.written.String(), err)
	}
	_ = writer.Close()
}

// resetOnCloseBody blocks reads until Close, then fails them as a carrier stream the edge reset itself does. Close
// returns only once the test closes read (after the wrapped read returned), so the read's failure always reaches the
// telemetry before Close's own end.
type resetOnCloseBody struct{ closed, read chan struct{} }

func (b *resetOnCloseBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, errors.New("stream reset")
}
func (b *resetOnCloseBody) Close() error { close(b.closed); <-b.read; return nil }

// 12-17 GO-80/GO-7U/GO-7V: a WebSocket's visitor closed it (the canary's 90 s hold ends with close 1000); the upgrade
// proxy then closed its side, and the copy still reading the other side failed with the edge's own teardown (a local
// stream reset, "use of closed network connection"). Each was reported as an edge forwarding failure.
func TestRequestTelemetryOwnCloseOfUpgradedStreamIsNotAFailure(t *testing.T) {
	t.Run("origin side", func(t *testing.T) {
		producer, metrics, _ := newTestRequestTelemetry(t)
		origin := &resetOnCloseBody{closed: make(chan struct{}), read: make(chan struct{})}
		transport := producer.RoundTripper(telemetryRoundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusSwitchingProtocols, ProtoMajor: 1, Body: origin, Header: make(http.Header), Request: request}, nil
		}))
		upgrade := httptest.NewRequest(http.MethodGet, "http://origin.invalid/socket", nil)
		upgrade.Header.Set("Connection", "Upgrade")
		upgrade.Header.Set("Upgrade", "websocket")
		response, err := transport.RoundTrip(upgrade)
		if err != nil {
			t.Fatal(err)
		}
		read := make(chan error, 1)
		go func() { _, err := response.Body.Read(make([]byte, 8)); close(origin.read); read <- err }()
		time.Sleep(20 * time.Millisecond) // the read is blocked in the body before Close
		_ = response.Body.Close()
		if err := <-read; err == nil {
			t.Fatal("blocked read did not fail")
		}
		samples := metrics.Snapshot()
		if got := metricValue(samples, edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "failed"); got != 0 {
			t.Fatalf("own close counted as %d failed requests", got)
		}
		if got := metricValue(samples, edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "success"); got != 1 {
			t.Fatalf("success count = %d", got)
		}
	})
	t.Run("visitor side", func(t *testing.T) {
		producer, metrics, _ := newTestRequestTelemetry(t)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		client, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		server, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		lifecycle := producer.startRequest(context.Background(), producer.infoFor(context.Background()), "websocket", true)
		conn := &trackedConn{Conn: server, lifecycle: lifecycle}
		read := make(chan error, 1)
		go func() { _, err := conn.Read(make([]byte, 8)); read <- err }()
		time.Sleep(20 * time.Millisecond) // the read is blocked in the kernel before Close
		_ = conn.Close()
		if err := <-read; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read error = %v, want the closed-connection error", err)
		}
		samples := metrics.Snapshot()
		if got := metricValue(samples, edgetelemetry.MetricEdgeRequests, "websocket", "failed"); got != 0 {
			t.Fatalf("own close counted as %d failed requests", got)
		}
		if got := metricValue(samples, edgetelemetry.MetricEdgeRequests, "websocket", "success"); got != 1 {
			t.Fatalf("success count = %d", got)
		}
	})
}

// 12-17 GO-82/GO-88: one branded 502/503 page went to the tracker twice, as the page (error_page_served) and again as
// the request's 5xx end (reportFailure "request failed with status 502"). The page is the request's one event.
func TestEdgeErrorPageIsTheRequestsOnlyFailureEvent(t *testing.T) {
	producer, _, _ := newTestRequestTelemetry(t)
	unreported := true
	handler := producer.Handler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Paperboat-Error", "upstream_unavailable")
		writeErrorPage(writer, http.StatusBadGateway, upstreamUnavailableMessage)
		unreported = firstFailureOfRequest(request.Context())
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://edge.invalid/", nil))
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", response.Code)
	}
	if unreported {
		t.Fatal("the page's request was still unreported: its 5xx end would be a second event")
	}
}
