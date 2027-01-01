package httpapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type routeHealthStore struct {
	mu      sync.Mutex
	records []supportreport.Record
}

func (s *routeHealthStore) Save(_ context.Context, record supportreport.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return nil
}
func (s *routeHealthStore) Lookup(context.Context, string, string, string, bool) ([]supportreport.Record, error) {
	return nil, nil
}
func (s *routeHealthStore) Cleanup(context.Context) error { return nil }

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// testRouteHealth is a counter on a hand-moved clock whose reports are read from its log.
func testRouteHealth(logs *lockedBuffer) (*routeHealth, *time.Time) {
	clock := time.Unix(1_800_000_000, 0)
	health := newRouteHealth(nil, slog.New(slog.NewJSONHandler(logs, nil)))
	health.now = func() time.Time { return clock }
	return health, &clock
}

// routeWindow fills one window with good and bad answers of one route, then ends it with a request of another route.
func routeWindow(health *routeHealth, clock *time.Time, route string, good, failed, slow int) {
	for range good {
		health.observe(route, 200, 10*time.Millisecond, false)
	}
	for range failed {
		health.observe(route, 503, 10*time.Millisecond, false)
	}
	for range slow {
		health.observe(route, 200, 10*time.Second, false)
	}
	*clock = clock.Add(routeHealthWindow)
	health.observe("GET /healthz", 200, time.Millisecond, false)
}

func TestRouteHealthThresholdOnceAndRecovery(t *testing.T) {
	var logs lockedBuffer
	health, clock := testRouteHealth(&logs)
	const route = "GET /v1/usage"
	counts := func() (unhealthy, recovered int) {
		return strings.Count(logs.String(), `"msg":"route unhealthy"`), strings.Count(logs.String(), `"msg":"route recovered"`)
	}
	expect := func(step string, wantUnhealthy, wantRecovered int) {
		t.Helper()
		if unhealthy, recovered := counts(); unhealthy != wantUnhealthy || recovered != wantRecovered {
			t.Fatalf("%s: unhealthy=%d recovered=%d, want %d and %d\n%s", step, unhealthy, recovered, wantUnhealthy, wantRecovered, logs.String())
		}
	}
	routeWindow(health, clock, route, 0, 9, 0)
	expect("below the minimum count", 0, 0)
	routeWindow(health, clock, route, 8, 1, 1)
	expect("exactly 20% bad", 0, 0)
	routeWindow(health, clock, route, 1, 2, 15)
	expect("over the threshold", 1, 0)
	for _, expected := range []string{`"route_template":"GET /v1/usage"`, `"route_total":"18"`, `"route_5xx":"2"`, `"route_slow":"15"`, `"route_p90_ms":"10000"`, `"operation":"route_latency"`} {
		if !strings.Contains(logs.String(), expected) {
			t.Errorf("report omitted %s: %s", expected, logs.String())
		}
	}
	routeWindow(health, clock, route, 0, 20, 0)
	expect("still bad", 1, 0)
	routeWindow(health, clock, route, 3, 0, 0)
	routeWindow(health, clock, route, 3, 0, 0)
	expect("too few requests to judge a recovery", 1, 0)
	routeWindow(health, clock, route, 4, 0, 0)
	expect("recovered once enough requests were seen", 1, 1)
	routeWindow(health, clock, route, 20, 0, 0)
	expect("recovery is reported once", 1, 1)
	routeWindow(health, clock, route, 0, 20, 0)
	expect("a new incident is reported again", 2, 1)
}

func TestRouteHealthCountsClientClosedAsSlowOnly(t *testing.T) {
	var logs lockedBuffer
	health, clock := testRouteHealth(&logs)
	for range 20 {
		health.observe("GET /v1/usage", statusClientClosedRequest, time.Second, false)
	}
	routeWindow(health, clock, "GET /v1/usage", 0, 0, 0)
	if strings.Contains(logs.String(), "route unhealthy") {
		t.Fatalf("a quick client hang-up counted as a failure: %s", logs.String())
	}
	for range 20 {
		health.observe("GET /v1/usage", statusClientClosedRequest, 10*time.Second, false)
	}
	routeWindow(health, clock, "GET /v1/usage", 0, 0, 0)
	if !strings.Contains(logs.String(), `"route_5xx":"0"`) || !strings.Contains(logs.String(), `"route_slow":"20"`) {
		t.Fatalf("slow requests the caller gave up on were not reported: %s", logs.String())
	}
}

// Through the middleware: one counter per route pattern whatever the URL, one for everything unmatched, and no
// "slow" for streams, long polls or hijacked connections.
func TestRouteHealthMiddlewareKeysAndStreamExclusion(t *testing.T) {
	var logs lockedBuffer
	health, clock := testRouteHealth(&logs)
	health.slow = time.Millisecond
	mux := http.NewServeMux()
	wait := func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}
	mux.HandleFunc("GET /v1/machines/{id}", wait)
	mux.HandleFunc("GET /v1/tunnels/{tunnel_id}/events", wait)
	mux.HandleFunc("POST /v1/machine-events/wait", wait)
	mux.HandleFunc("POST "+deviceTokenPath, wait)
	mux.HandleFunc("GET /v1/socket", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		time.Sleep(3 * time.Millisecond)
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		_ = conn.Close()
	})
	mux.HandleFunc("/", NotOnThisServer)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	done := make(chan struct{}, 1)
	handler := accessLogWithHealth(logger, mux, health, timeout(time.Second, logger, matchedRoute(mux)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		done <- struct{}{}
	}))
	defer server.Close()
	send := func(method, path, accept string) {
		t.Helper()
		request, err := http.NewRequest(method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if accept != "" {
			request.Header.Set("Accept", accept)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		<-done
	}
	for i := range 12 {
		id := string(rune('a' + i))
		send("GET", "/v1/machines/machine_"+id, "")
		send("GET", "/v1/tunnels/tunnel_"+id+"/events", "text/event-stream")
		send("POST", "/v1/machine-events/wait", "")
		send("POST", deviceTokenPath, "")
		send("GET", "/v1/socket", "")
		send("GET", "/nothing/"+id, "")
	}
	var keys []string
	health.routes.Range(func(key, _ any) bool {
		keys = append(keys, key.(string))
		return true
	})
	if len(keys) != 6 {
		t.Fatalf("routes are not keyed by pattern: %v", keys)
	}
	*clock = clock.Add(routeHealthWindow)
	send("GET", "/nothing/last", "")
	logged := logs.String()
	if strings.Count(logged, `"msg":"route unhealthy"`) != 1 || !strings.Contains(logged, `"route_template":"GET /v1/machines/{id}"`) || strings.Contains(logged, "machine_a") {
		t.Fatalf("want only the ordinary slow route, by pattern: %s", logged)
	}
}

// The event goes through the real recorder to a Sentry-compatible endpoint: a field its validator refuses would drop
// it silently.
func TestRouteHealthReachesTheRealRecorder(t *testing.T) {
	var sent lockedBuffer
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(&sent, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()
	store := &routeHealthStore{}
	disabled := false
	reporter, err := supportreport.New(store, supportreport.Config{Enabled: true, DSN: strings.Replace(sink.URL, "://", "://public@", 1) + "/1", Release: "server-test", Environment: "test", LogsEnabled: &disabled, MetricsEnabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	health, clock := testRouteHealth(&logs)
	health.reporter = reporter
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- reporter.Run(ctx) }()
	for range 18 {
		health.observe("GET /v1/usage", 503, 10*time.Second, false)
		health.observe("GET /v1/machines/{id}", 500, time.Millisecond, false)
	}
	routeWindow(health, clock, "GET /v1/usage", 0, 0, 0)
	for range 10 {
		health.observe("GET /v1/machines/{id}", 200, time.Millisecond, false)
	}
	routeWindow(health, clock, "GET /v1/usage", 10, 0, 0)
	cancel()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("reporter did not stop")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	incidents := map[string]supportreport.Record{}
	recovered := 0
	for _, record := range store.records {
		switch record.Code {
		case "service_failed":
			if record.Operation != "route_error" || record.Stage != "http_handler" || record.Outcome != "failed" || record.Severity != "error" {
				t.Fatalf("incident=%+v", record)
			}
			incidents[record.Reference] = record
		case "worker_recovered":
			if _, ok := incidents[record.Reference]; !ok || record.Outcome != "success" || record.Operation != "route_error" || record.Stage != "worker_recovery" {
				t.Fatalf("recovery does not close its incident: %+v", record)
			}
			recovered++
		default:
			t.Fatalf("unexpected record %+v", record)
		}
	}
	if len(incidents) != 2 || recovered != 2 {
		t.Fatalf("incidents=%d recovered=%d records=%+v", len(incidents), recovered, store.records)
	}
	body := sent.String()
	for _, expected := range []string{`"route_template":"GET /v1/usage"`, `"route_template":"GET /v1/machines/{id}"`, `"route_total":"18"`, `"route_5xx":"18"`, `"route_slow":"0"`, `"route_p90_ms":"10000"`, `"operation":"route_error"`, `"code":"service_failed"`} {
		if !strings.Contains(body, expected) {
			t.Errorf("sent events omitted %s: %s", expected, body)
		}
	}
}

// A request whose caller gave up while its handler wrote nothing must not be logged as "status=200 response_bytes=0".
func TestHungUpRequestWithNoAnswerIsNotLoggedAs200(t *testing.T) {
	var logs lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithCancel(context.Background())
	released := make(chan struct{})
	handler := accessLogWithHealth(logger, nil, nil, timeout(time.Minute, logger, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
		close(released)
	})))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/usage", nil).WithContext(ctx))
	<-released
	if !strings.Contains(logs.String(), `"status":499`) || strings.Contains(logs.String(), `"status":200`) {
		t.Fatalf("log=%s", logs.String())
	}
}
