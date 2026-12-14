package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// refusedConnectError is the error pgx returns while PostgreSQL is down: a *pgconn.ConnectError around ECONNREFUSED.
func refusedConnectError(t *testing.T) error {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	_, err = pgconn.Connect(context.Background(), "postgres://u@"+address+"/d?sslmode=disable&connect_timeout=1")
	var connect *pgconn.ConnectError
	if !errors.As(err, &connect) {
		t.Fatalf("closed port gave %T, want *pgconn.ConnectError", err)
	}
	return err
}

// A saturated database answers 503 database_busy (service_busy for an inner deadline) with Retry-After (F21-03),
// never a bare 500: a lock wait past
// lock_timeout, a statement past statement_timeout, no free server connection, or the request pool's acquire bound
// ending while the request is still live. A broken query stays a 500, and a request whose own deadline passed is
// left to the timeout middleware.
func TestSaturatedServiceAnswers503WithRetryAfter(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name   string
		cause  error
		ctx    context.Context
		status int
		code   string
	}{
		{"lock timeout", fmt.Errorf("update: %w", &pgconn.PgError{Code: "55P03"}), context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"statement timeout", &pgconn.PgError{Code: "57014"}, context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"too many connections", &pgconn.PgError{Code: "53300"}, context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"connection lost without a shutdown code", fmt.Errorf("load: %w", fmt.Errorf("%w: %w", db.ErrConnectionLost, errors.New("unexpected EOF"))), context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"serialization race outlived its replays", fmt.Errorf("approve: %w", &pgconn.PgError{Code: "40001"}), context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"database shutting down", fmt.Errorf("session: %w", &pgconn.PgError{Code: "57P03"}), context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"admin shutdown", &pgconn.PgError{Code: "57P01"}, context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"crash shutdown", &pgconn.PgError{Code: "57P02"}, context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"connection refused", fmt.Errorf("session: %w", refusedConnectError(t)), context.Background(), http.StatusServiceUnavailable, "database_busy"},
		{"acquire bound", fmt.Errorf("list: %w", context.DeadlineExceeded), context.Background(), http.StatusServiceUnavailable, "service_busy"},
		{"request deadline passed", context.DeadlineExceeded, expired, http.StatusInternalServerError, ""},
		{"broken query", &pgconn.PgError{Code: "42601"}, context.Background(), http.StatusInternalServerError, ""},
		{"other failure", errors.New("boom"), context.Background(), http.StatusInternalServerError, ""},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/v1/machines", nil).WithContext(test.ctx)
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", test.cause)
		busy := test.status == http.StatusServiceUnavailable
		if w.Code != test.status || (w.Header().Get("Retry-After") != "") != busy {
			t.Fatalf("%s: status %d, Retry-After %q", test.name, w.Code, w.Header().Get("Retry-After"))
		}
		if busy && !strings.Contains(w.Body.String(), `"code":"`+test.code+`"`) {
			t.Fatalf("%s: body %s", test.name, w.Body.String())
		}
	}
}

// requireAuth answers a database that is down with 503 database_busy, not a bare 500 (2026-12-13: a 7 s PostgreSQL
// restart gave /v1/me, /v1/previews and /v1/machines a 500 internal_error).
func TestRequireAuthDatabaseDownAnswers503(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: "postgres://u@" + address + "/d?sslmode=disable&connect_timeout=1"})
	if err != nil {
		t.Fatalf("open lazy store: %T", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	service := auth.NewService(store, nil, nil, []string{"test-key"}, false)
	handler := requireAuth(service, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("protected handler ran") }))
	r := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	r.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: "session"})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), `"code":"database_busy"`) {
		t.Fatalf("status %d Retry-After %q body %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
}
