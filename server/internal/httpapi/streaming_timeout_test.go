package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Streaming headers are not a streaming route: only the path allow-list lifts the request timeout.
func TestStreamingHeadersDoNotLiftTheRequestTimeoutOnOrdinaryRoutes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The handler is slow. It returns when the request context ends, or after a bound so that a
	// broken timeout fails the test instead of hanging it.
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return // timed out: the middleware answers
		case <-time.After(5 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	})
	tests := []struct {
		name   string
		header map[string]string
	}{
		{name: "event stream accept", header: map[string]string{"Accept": "text/event-stream"}},
		{name: "websocket upgrade", header: map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := requestID(timeout(20*time.Millisecond, logger, slow))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/workspaces", nil)
			for name, value := range test.header {
				req.Header.Set(name, value)
			}
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"provider_unavailable"`) {
				t.Fatalf("status = %d, body = %s; want the request timeout", rec.Code, rec.Body.String())
			}
		})
	}
}

// Variables may arrive over a slow line: once signed in, the body is read past the request timeout and the server's
// ReadTimeout. A visitor who is refused keeps the connection no longer than that ReadTimeout.
func TestVariablesOutliveTheRequestTimeout(t *testing.T) {
	const short = 100 * time.Millisecond
	server := httptest.NewUnstartedServer(timeout(short, slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut { // the visitor who is not signed in
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if vaultBodyLimit(r.URL.Path) > 0 {
			allowVaultBodyTime(w, r)
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != "slow" {
			w.WriteHeader(http.StatusBadRequest)
		}
	})))
	server.Config.ReadTimeout = short
	server.Start()
	defer server.Close()
	for path, want := range map[string]bool{"/v1/environment/scopes/personal/account_a/records": true, "/v1/environment/teams/team_a/rotate": true, "/v1/environment/scopes": false} {
		body, writer := io.Pipe()
		go func() {
			time.Sleep(4 * short)
			_, _ = io.WriteString(writer, "slow")
			_ = writer.Close()
		}()
		response, err := http.Post(server.URL+path, "application/json", body)
		if err == nil {
			_ = response.Body.Close()
		}
		if got := err == nil && response.StatusCode == http.StatusOK; got != want {
			t.Errorf("%s: a slow body was read: %v, want %v", path, got, want)
		}
	}

	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "PUT /v1/environment/scopes/personal/account_a/records HTTP/1.1\r\nHost: example.test\r\nContent-Length: 100000\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	go func() { // never finishes the body; ends when the connection is closed
		for {
			if _, err := io.WriteString(conn, "x"); err != nil {
				return
			}
			time.Sleep(short / 4)
		}
	}()
	if err := conn.SetReadDeadline(time.Now().Add(20 * short)); err != nil {
		t.Fatal(err)
	}
	// A reset counts as closed too; only our own deadline means the server still holds the connection.
	var timedOut net.Error
	if _, err := io.ReadAll(conn); errors.As(err, &timedOut) && timedOut.Timeout() {
		t.Error("a refused visitor still holds the connection past the server's ReadTimeout")
	}
}

// The time follows the announced size, up to what the route takes; without a size, and elsewhere, it is five minutes.
func TestALargeUploadGetsTimeForASlowLine(t *testing.T) {
	const rotate = "/v1/environment/teams/team_a/rotate"
	largest := vaultBodyLimit(rotate)
	for _, test := range []struct {
		path   string
		length int64
		want   time.Duration
	}{
		{rotate, 1 << 20, 5 * time.Minute}, {rotate, -1, 5 * time.Minute},
		{rotate, largest, time.Duration(largest>>16) * time.Second}, {rotate, 1 << 40, time.Duration(largest>>16) * time.Second},
		{"/v1/environment/scopes", 1 << 40, 5 * time.Minute},
	} {
		r := httptest.NewRequest(http.MethodPost, test.path, nil)
		r.ContentLength = test.length
		if got := vaultBodyTime(r); got != test.want {
			t.Errorf("%s with %d bytes: %s, want %s", test.path, test.length, got, test.want)
		}
	}
	if slow := time.Duration(largest*8/1_000_000) * time.Second; time.Duration(largest>>16)*time.Second < slow {
		t.Errorf("the largest upload does not fit at 1 Mbit/s (%s)", slow)
	}
}

// A streaming route keeps its request context and its response past the server's ReadTimeout,
// which applies to every other request on the connection.
func TestStreamingRouteOutlivesServerReadTimeout(t *testing.T) {
	cfg := config.Default()
	cfg.HTTP.RequestTimeout = 20 * time.Millisecond
	router := NewRouter(Options{
		Config: cfg,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OverrideHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				t.Error("streaming request context was canceled by the server read timeout")
			case <-time.After(150 * time.Millisecond):
			}
			_, _ = w.Write([]byte("done"))
		}),
	})
	server := httptest.NewUnstartedServer(router)
	server.Config.ReadTimeout = 50 * time.Millisecond
	server.Start()
	defer server.Close()
	req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/tunnels/tun_1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "done" {
		t.Fatalf("status = %d, body = %q", resp.StatusCode, body)
	}
}

// An allow-listed event route streams only when asked for its event stream; its JSON representation is
// an ordinary request and keeps the request timeout.
func TestEventRouteJSONKeepsTheRequestTimeout(t *testing.T) {
	for _, c := range []struct {
		accept    string
		streaming bool
	}{{"", false}, {"application/json", false}, {"text/event-stream", true}} {
		req := httptest.NewRequest(http.MethodGet, "/v1/tunnels/prv_1/events", nil)
		if c.accept != "" {
			req.Header.Set("Accept", c.accept)
		}
		if got := isStreamingRoute(req); got != c.streaming {
			t.Fatalf("events with Accept %q: streaming=%v, want %v", c.accept, got, c.streaming)
		}
	}
}

// The edge's browser-terminal control socket is a websocket that outlives the request timeout: behind the timeout
// and gzip wrappers (the edge sends a bearer credential) its upgrade wrote 101 and then failed to hijack, so every browser attach died within a millisecond.
func TestEdgeBrowserTerminalControlUpgradesPastTheRequestTimeout(t *testing.T) {
	cfg := config.Default()
	cfg.HTTP.RequestTimeout = 20 * time.Millisecond
	router := NewRouter(Options{
		Config: cfg,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OverrideHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connection, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer connection.CloseNow()
			kind, message, err := connection.Read(r.Context())
			if err == nil {
				time.Sleep(60 * time.Millisecond) // past the request timeout
				if r.Context().Err() != nil {
					return
				}
				_ = connection.Write(r.Context(), kind, message)
			}
		}),
	})
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connection, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/edge/browser-terminal/control", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer edge"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.CloseNow()
	if err := connection.Write(ctx, websocket.MessageText, []byte("ticket")); err != nil {
		t.Fatal(err)
	}
	if _, message, err := connection.Read(ctx); err != nil || string(message) != "ticket" {
		t.Fatalf("echo = %q, %v; want the socket to outlive the request timeout", message, err)
	}
}

// Finishing a GitHub connect outlives the ordinary request timeout; nothing beside it does.
func TestGitHubConnectOutlivesTheRequestTimeout(t *testing.T) {
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(150 * time.Millisecond):
			w.WriteHeader(http.StatusNoContent)
		}
	})
	handler := requestID(timeout(20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)), slow))
	for path, want := range map[string]int{"/v1/github/oauth/callback": http.StatusNoContent, "/v1/github/oauth/start": http.StatusServiceUnavailable} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != want {
			t.Fatalf("%s status = %d, want %d: %s", path, rec.Code, want, rec.Body.String())
		}
	}
}
