package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestReadinessAsksTheEdition(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r := readinessChecker{db: store, draining: new(atomic.Bool)}
	if err := r.Ready(context.Background()); err != nil {
		t.Fatalf("the core alone is not ready: %v", err)
	}
	r.edition = func() error { return errors.New("the provider is not configured") }
	if err := r.Ready(context.Background()); err == nil {
		t.Fatal("an edition that is not configured was ignored")
	}
}

// The core without an edition (server/ee) starts and serves, says that people sign in with accounts of its own, and refuses the hosted sign-in.
func TestCoreServerStartsWithoutASignInProvider(t *testing.T) {
	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	var logs bytes.Buffer
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer application.db.Close()
	if !strings.Contains(logs.String(), "people sign in with this server's own accounts") {
		t.Fatalf("the server does not say how people sign in: %s", logs.String())
	}
	health := httptest.NewRecorder()
	application.server.Handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("healthz = %d", health.Code)
	}
	if _, _, err := auth.NewService(application.db, nil, nil, nil, false).VerifyCallback(t.Context(), auth.CallbackInput{Code: "code"}); !errors.Is(err, auth.ErrNoSignInProvider) {
		t.Fatalf("a sign-in without a provider = %v", err)
	}
}
