package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestASecondConnectionOnAGoroutineThatHoldsOneFailsOnPostgres(t *testing.T) {
	var failed string
	fail := nestedFailed
	nestedFailed = func(message string) { failed = message }
	t.Cleanup(func() { nestedFailed = fail })
	n := &nestedAcquires{held: map[*pgx.Conn]heldConn{}}
	one := new(pgx.Conn)
	n.acquired(one) // from a test: another request's
	n.starting(t.Context())
	if len(n.held) != 0 {
		t.Fatal("a test's own connection is recorded as held")
	}
	n.held[one] = heldConn{goroutineID(), "holder.go:1\n"}
	taken := func() string {
		failed = ""
		n.starting(t.Context())
		return failed
	}
	if message := taken(); !strings.Contains(message, "holder.go:1") || !strings.Contains(message, "nested_acquire_postgres_test.go:") {
		t.Fatalf("a second connection: %q, want both places named", message)
	}
	other := make(chan string)
	go func() { other <- taken() }()
	if message := <-other; message != "" {
		t.Fatalf("another goroutine's connection: %s", message)
	}
	n.released(one)
	if message := taken(); message != "" {
		t.Fatalf("after the release: %s", message)
	}

	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// Both ways in reach the check, and what they release is forgotten.
	nested := store.pool.Config().ConnConfig.Tracer.(boundedAcquire).nested
	nested.mu.Lock()
	nested.held[one] = heldConn{goroutineID(), "holder.go:1\n"}
	nested.mu.Unlock()
	for name, query := range map[string]func(){
		"SQL":  func() { _, _ = store.SQL().ExecContext(context.Background(), "SELECT 1") },
		"Pool": func() { _, _ = store.Pool().Exec(context.Background(), "SELECT 1") },
	} {
		failed = ""
		if query(); failed == "" {
			t.Errorf("%s took a second connection", name)
		}
	}
	nested.released(one)
	failed = ""
	if err := store.WarmPool(t.Context(), 3); err != nil || failed != "" {
		t.Fatalf("warming the pool: %v %s", err, failed)
	}
	// Work queued in a transaction that fails runs once its connection is back, and at once on a context that outlived it.
	var order []string
	var outlived context.Context
	refusal := errors.New("refused")
	if err := store.InTx(t.Context(), func(ctx context.Context, _ *Tx) error {
		outlived = ctx
		AfterTx(ctx, func() {
			nested.mu.Lock()
			defer nested.mu.Unlock()
			order = append(order, fmt.Sprintf("written, %d held", len(nested.held)))
		})
		order = append(order, "refused")
		return refusal
	}); !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	AfterTx(outlived, func() { order = append(order, "at once") })
	if got := strings.Join(order, "; "); got != "refused; written, 0 held; at once" {
		t.Fatalf("work after a transaction: %s", got)
	}
	nested.mu.Lock()
	defer nested.mu.Unlock()
	if len(nested.held) != 0 {
		t.Fatalf("%d connections still count as held", len(nested.held))
	}
}
