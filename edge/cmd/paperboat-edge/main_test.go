package main

import (
	"context"
	"github.com/pinksaucepasta/paperboat/shared/health"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
)

func TestCarrierEndpointFromDeploymentIsSeparateAndComplete(t *testing.T) {
	deployment := config.Deployment{ConnectorAdvertiseHost: "edge.example.test", CarrierTCPListenAddress: "0.0.0.0:7272", CarrierQUICListenAddress: "0.0.0.0:7273"}
	endpoint, err := carrierEndpointFromDeployment(deployment)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint == nil || endpoint.Host != "edge.example.test" || endpoint.TCPPort != 7272 || endpoint.QUICPort != 7273 {
		t.Fatalf("carrier endpoint = %+v", endpoint)
	}
	if _, err := carrierEndpointFromDeployment(config.Deployment{ConnectorAdvertiseHost: "edge.example.test", CarrierTCPListenAddress: "0.0.0.0:7272"}); err == nil {
		t.Fatal("incomplete carrier endpoint accepted")
	}
	if endpoint, err := carrierEndpointFromDeployment(config.Deployment{}); err == nil || endpoint != nil {
		t.Fatalf("empty carrier endpoint = %+v, %v", endpoint, err)
	}
}

func TestLiveCarrierHTTPCompositionPreservesStreamingAndSharesTelemetry(t *testing.T) {
	metrics := edgetelemetry.NewMetrics()
	events, err := sharedtelemetry.NewEventLogWithQueue(64, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	carrierTelemetry, err := datacarrier.NewCarrierTelemetry(datacarrier.CarrierTelemetryConfig{
		Metrics: metrics,
		Events:  events,
		Info: datacarrier.StreamInfo{
			IDs:           sharedtelemetry.SafeIDs{EdgeNodeID: "edge_1"},
			CorrelationID: "corr_edge_carrier",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	requestTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{Metrics: metrics, Events: events, Info: edgehttp.RequestInfo{IDs: sharedtelemetry.SafeIDs{EdgeNodeID: "edge_1"}, RouteKind: "tunnel_https_wss"}})
	if err != nil {
		t.Fatal(err)
	}
	gatewayTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{Metrics: metrics, Events: events, Info: edgehttp.RequestInfo{IDs: sharedtelemetry.SafeIDs{EdgeNodeID: "edge_1"}}})
	if err != nil {
		t.Fatal(err)
	}
	gateway := gatewayTelemetry.Handler(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	gatewayRecorder := httptest.NewRecorder()
	gateway.ServeHTTP(gatewayRecorder, httptest.NewRequest(http.MethodGet, "https://gateway.example.test/health", nil))
	if gatewayRecorder.Code != http.StatusNoContent {
		t.Fatalf("gateway status = %d", gatewayRecorder.Code)
	}
	transport := requestTelemetry.RoundTripper(&carrierTelemetryRoundTripper{
		Next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("streamed response")), Request: request}, nil
		}),
		Telemetry: carrierTelemetry,
		RouteKind: "tunnel_https_wss",
		NodeID:    "edge_1",
	})
	request := httptest.NewRequest(http.MethodGet, "https://tunnel.example.test/stream", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != "streamed response" {
		t.Fatalf("response body = %q", payload)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if got := requestMetricValue(metrics.Snapshot(), edgetelemetry.MetricActiveStreams); got != 0 {
		t.Fatalf("active carrier streams = %d", got)
	}
	if got := requestMetricValue(metrics.Snapshot(), edgetelemetry.MetricTrafficBytes, "ingress"); got != uint64(len("streamed response")) {
		t.Fatalf("carrier response bytes = %d", got)
	}
	if got := requestMetricValue(metrics.Snapshot(), edgetelemetry.MetricRouteRequests, "tunnel_https_wss", "success"); got != 1 {
		t.Fatalf("tunnel route request successes = %d", got)
	}
	if got := requestMetricValue(metrics.Snapshot(), edgetelemetry.MetricEdgeRequests, "https", "success"); got != 1 {
		t.Fatalf("gateway edge request successes = %d", got)
	}
	var opened, closed int
	for _, event := range events.Snapshot() {
		switch event.Name {
		case "carrier_stream_opened":
			opened++
		case "carrier_stream_closed":
			closed++
		}
	}
	if opened != 1 || closed != 1 {
		t.Fatalf("carrier stream lifecycle opened=%d closed=%d", opened, closed)
	}
}

func TestTelemetryLifecycleReportsStartupReadinessAndShutdown(t *testing.T) {
	healthTracker, err := edgetelemetry.NewHealthTracker(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	metrics := edgetelemetry.NewMetrics()
	events, err := sharedtelemetry.NewEventLogWithQueue(16, 16)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := newTelemetryLifecycle(healthTracker, metrics, events)
	if err := lifecycle.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := healthTracker.Snapshot().Dimensions.Service; state.Status != health.StatusDegraded || state.Code != "service_starting" {
		t.Fatalf("starting health = %+v", state)
	}
	if err := lifecycle.MarkReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := healthTracker.Snapshot().Dimensions.Service; state.Status != health.StatusReady || state.Code != "service_ready" {
		t.Fatalf("ready health = %+v", state)
	}
	if err := lifecycle.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := healthTracker.Snapshot().Dimensions.Service; state.Status != health.StatusDown || state.Code != "service_shutdown" {
		t.Fatalf("shutdown health = %+v", state)
	}
	var names []string
	for _, event := range events.Snapshot() {
		names = append(names, event.Name)
	}
	if len(names) != 3 || names[0] != "edge_service_starting" || names[1] != "edge_service_ready" || names[2] != "edge_service_shutdown" {
		t.Fatalf("lifecycle events = %v", names)
	}
	if _, accepted, err := events.TryRecord(sharedtelemetry.EventInput{At: time.Now(), Severity: sharedtelemetry.SeverityInfo, Component: health.DimensionService, Name: "after_close", Code: "after_close", Outcome: sharedtelemetry.OutcomeStateChange, Message: "ignored", CorrelationID: "corr_after_close", Retry: health.RetryNone}); err != nil || accepted {
		t.Fatalf("event after close accepted=%v err=%v", accepted, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func requestMetricValue(samples []sharedmetrics.Sample, name string, labels ...string) uint64 {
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

type upgradeOrigin struct {
	io.Reader
	written strings.Builder
}

func (o *upgradeOrigin) Write(payload []byte) (int, error) { return o.written.Write(payload) }
func (o *upgradeOrigin) Close() error                      { return nil }

// A WebSocket upgrade through the live composition must carry client bytes to
// the origin: the carrier telemetry stream used to refuse every write on a 101.
func TestLiveCarrierCompositionCarriesClientBytesAfterUpgrade(t *testing.T) {
	metrics := edgetelemetry.NewMetrics()
	events, err := sharedtelemetry.NewEventLogWithQueue(64, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	carrierTelemetry, err := datacarrier.NewCarrierTelemetry(datacarrier.CarrierTelemetryConfig{
		Metrics: metrics, Events: events,
		Info: datacarrier.StreamInfo{IDs: sharedtelemetry.SafeIDs{EdgeNodeID: "edge_1"}, CorrelationID: "corr_edge_carrier"},
	})
	if err != nil {
		t.Fatal(err)
	}
	requestTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{Metrics: metrics, Events: events, Info: edgehttp.RequestInfo{IDs: sharedtelemetry.SafeIDs{EdgeNodeID: "edge_1"}, RouteKind: "tunnel_https_wss"}})
	if err != nil {
		t.Fatal(err)
	}
	origin := &upgradeOrigin{Reader: strings.NewReader("frames")}
	transport := requestTelemetry.RoundTripper(&carrierTelemetryRoundTripper{
		Next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusSwitchingProtocols, ProtoMajor: 1, Header: make(http.Header), Body: origin, Request: request}, nil
		}),
		Telemetry: carrierTelemetry, RouteKind: "tunnel_https_wss", NodeID: "edge_1",
	})
	request := httptest.NewRequest(http.MethodGet, "https://app.example.test/socket", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	writer, ok := response.Body.(io.Writer)
	if !ok {
		t.Fatal("101 body is not writable")
	}
	if _, err := writer.Write([]byte("client-frame")); err != nil || origin.written.String() != "client-frame" {
		t.Fatalf("client bytes did not reach the origin: wrote %q err=%v", origin.written.String(), err)
	}
	_ = response.Body.Close()
}

// A Caddy/Traefik origin behind a tunnel retries ACME HTTP-01 forever; the edge answers its validation
// with a 404 its client logs, instead of redirecting it into the tunnel. Other port-80 requests go to HTTPS.
func TestPortEightyAnswersOriginACMEInsteadOfRedirecting(t *testing.T) {
	handler := portEightyHandler()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://app.example.test/.well-known/acme-challenge/token123", nil))
	if recorder.Code != http.StatusNotFound || recorder.Header().Get("X-Paperboat-Error") != "acme_behind_tunnel" || recorder.Header().Get("Location") != "" || !strings.Contains(recorder.Body.String(), "Use HTTPS for this address") {
		t.Fatalf("ACME validation answer = %d %q location=%q", recorder.Code, recorder.Body.String(), recorder.Header().Get("Location"))
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://app.example.test:80/login?next=/", nil))
	if recorder.Code != http.StatusPermanentRedirect || recorder.Header().Get("Location") != "https://app.example.test/login?next=/" {
		t.Fatalf("redirect = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
}

// The port 80 listener is the HTTP-01 handler in front of portEightyHandler, as main wires it: an origin's ACME
// validation for a name the edge issued no response for reaches the explanation, not a bare 404 (F8-12).
func TestPortEightyListenerExplainsOriginACMEBehindTheIssuedResponses(t *testing.T) {
	handler := (&control.IngressAuthority{}).HTTP01Handler(portEightyHandler())
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://app.example.test/.well-known/acme-challenge/token123", nil))
	if recorder.Code != http.StatusNotFound || recorder.Header().Get("X-Paperboat-Error") != "acme_behind_tunnel" || !strings.Contains(recorder.Body.String(), "Use HTTPS for this address") {
		t.Fatalf("ACME validation answer = %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestVersionNamesTheSourceCommit(t *testing.T) {
	saved, savedCommit := version, commit
	t.Cleanup(func() { version, commit = saved, savedCommit })
	version, commit = "2026.01.02.3", ""
	if got := versionLine(); got != "paperboat-edge 2026.01.02.3" {
		t.Fatal(got)
	}
	commit = strings.Repeat("a", 40)
	if got := versionLine(); got != "paperboat-edge 2026.01.02.3 (revision "+commit+")" {
		t.Fatal(got)
	}
}
