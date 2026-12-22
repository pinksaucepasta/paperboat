package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestIsSerializationFailureRetriesOnlyPurePostgresLeaves(t *testing.T) {
	for _, code := range []string{"40001", "40P01"} {
		t.Run(code, func(t *testing.T) {
			cause := &pgconn.PgError{Code: code}
			if !isSerializationFailure(cause) || !isSerializationFailure(fmt.Errorf("wrapped: %w", cause)) {
				t.Fatalf("pure PostgreSQL failure %s was not recognized", code)
			}
		})
	}

	// The predicate-lock pool running full is transient and retried; any other 53200 is a real out-of-memory.
	full := &pgconn.PgError{Code: "53200", Message: "out of shared memory", Hint: `You might need to increase "max_pred_locks_per_transaction".`}
	if !isSerializationFailure(full) || !isSerializationFailure(fmt.Errorf("wrapped: %w", full)) {
		t.Fatal("an exhausted predicate-lock pool was not recognized")
	}
	if isSerializationFailure(&pgconn.PgError{Code: "53200", Message: "out of shared memory", Hint: `You might need to increase "max_locks_per_transaction".`}) {
		t.Fatal("another out-of-memory error was retried")
	}
	calls := 0
	if err := retrySerializable(context.Background(), func() error {
		if calls++; calls < 3 {
			return full
		}
		return nil
	}); err != nil || calls != 3 {
		t.Fatalf("retry on an exhausted pool: calls=%d err=%v", calls, err)
	}

	serializable := &pgconn.PgError{Code: "40001"}
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "joined operational failure", err: errors.Join(serializable, syscall.EIO)},
		{name: "cleanup failure", err: &transactionCleanupFailure{operation: serializable, rollback: syscall.EIO}},
		{name: "cyclic wrapper", err: cyclicTransactionErrorValue()},
		{name: "typed nil postgres error", err: typedNilPostgresError()},
		{name: "uncomparable leaf", err: uncomparableTransactionError{parts: []string{"unknown"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if isSerializationFailure(test.err) {
				t.Fatal("non-proven transaction error was classified as retryable")
			}
		})
	}

	// Comparability is not required for a complete unary wrapper chain; the
	// classifier does not use error values as map keys or call Error().
	uncomparable := uncomparableTransactionWrapper{cause: serializable, parts: []string{"wrapper"}}
	if !isSerializationFailure(uncomparable) {
		t.Fatal("uncomparable unary wrapper around a PostgreSQL error was rejected")
	}
}

// A callback that fails on a connection that is gone keeps its own error: the server ended the transaction with the
// session and nothing was committed, so there is no cleanup to report (it used to surface as a connLockError that hid
// the cause: 101 edge 503s, 2026-10-23..26).
func TestInTxKeepsCallbackErrorAfterConnectionLoss(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	cause := errors.New("private callback cause")
	callbackErr := panicFormattingTransactionError{cause: cause}
	calls := 0
	var connectionCloseErr error
	err := store.InTx(context.Background(), func(ctx context.Context, tx *Tx) error {
		calls++
		connectionCloseErr = tx.tx.Conn().Close(ctx)
		return callbackErr
	})
	if connectionCloseErr != nil {
		t.Fatalf("close transaction connection failed: %T", connectionCloseErr)
	}
	var cleanup *transactionCleanupFailure
	if errors.As(err, &cleanup) || !errors.Is(err, cause) {
		t.Fatalf("closed-connection rollback: cleanup failure=%t original=%t, want the callback's error alone", cleanup != nil, errors.Is(err, cause))
	}
	if calls != 1 {
		t.Fatalf("callback ran %d times, want one", calls)
	}
	queryCtx, cancelQuery := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelQuery()
	var one int
	if queryErr := store.Pool().QueryRow(queryCtx, "SELECT 1").Scan(&one); queryErr != nil || one != 1 {
		t.Fatalf("fresh query after closed-connection rollback: value=%d error_type=%T", one, queryErr)
	}
}

// Nothing was committed when the connection is gone, so a serialization failure is retried like any other.
func TestInTxRetriesSerializationFailureOnAClosedConnection(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	calls := 0
	err := store.InTx(context.Background(), func(ctx context.Context, tx *Tx) error {
		calls++
		if calls > 1 {
			return nil
		}
		if err := tx.tx.Conn().Close(ctx); err != nil {
			t.Fatalf("close transaction connection failed: %T", err)
		}
		return &pgconn.PgError{Code: "40001"}
	})
	if err != nil || calls != 2 {
		t.Fatalf("retry after closed connection: err=%v calls=%d, want nil and 2", err, calls)
	}
}

// A request that is canceled while its connection is healthy still rolls back (on a context of its own): the
// callback's error is reported alone and the connection returns to the pool.
func TestInTxRollsBackAfterTheRequestContextIsCanceled(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := store.Pool().Stat().NewConnsCount()
	err := store.InTx(ctx, func(ctx context.Context, tx *Tx) error {
		cancel()
		return ctx.Err()
	})
	var cleanup *transactionCleanupFailure
	if errors.As(err, &cleanup) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: cleanup failure=%t canceled=%t, want context.Canceled alone", cleanup != nil, errors.Is(err, context.Canceled))
	}
	var one int
	if err := store.Pool().QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("query after canceled request: %v", err)
	}
	if opened := store.Pool().Stat().NewConnsCount() - before; opened > 0 {
		t.Fatalf("a canceled request destroyed its pooled connection: %d new connections", opened)
	}
}

func openTransactionFailureTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run the transaction cleanup PostgreSQL test")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("open isolated transaction test database: %T", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close isolated transaction test database: %T", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("ping isolated transaction test database: %T", err)
	}
	return store
}

type panicFormattingTransactionError struct{ cause error }

func (panicFormattingTransactionError) Error() string   { panic("transaction error was formatted") }
func (e panicFormattingTransactionError) Unwrap() error { return e.cause }

type cycleTransactionError struct{ next error }

func (cycleTransactionError) Error() string   { return "cycle" }
func (e cycleTransactionError) Unwrap() error { return e.next }

func cyclicTransactionErrorValue() error {
	e := &cycleTransactionError{}
	e.next = e
	return e
}

type uncomparableTransactionError struct{ parts []string }

func (uncomparableTransactionError) Error() string { return "uncomparable" }

type uncomparableTransactionWrapper struct {
	cause error
	parts []string
}

func (uncomparableTransactionWrapper) Error() string   { return "uncomparable wrapper" }
func (e uncomparableTransactionWrapper) Unwrap() error { return e.cause }

func typedNilPostgresError() error {
	var pgErr *pgconn.PgError
	return pgErr
}

// F21-157: InTx and InTxUnderSessionLock replay serialization failures (40001) before their function runs the
// first time, so the callers that use them (every caller but the BeginSerializable ones, which wrap
// RetrySerializable and are tested in their packages) never see one.
func TestInTxAndSessionLockedTxReplayInjectedSerializationFailures(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	ctx := context.Background()
	for name, run := range map[string]func(fn func(context.Context, *Tx) error) error{
		"InTx": func(fn func(context.Context, *Tx) error) error { return store.InTx(ctx, fn) },
		"InTxUnderSessionLock": func(fn func(context.Context, *Tx) error) error {
			return store.InTxUnderSessionLock(ctx, "f21-157-session-lock", 1, fn)
		},
	} {
		serializationFaults.Store(2)
		pending := func() int { return int(serializationFaults.Load()) }
		restore := func() { serializationFaults.Store(0) }
		calls := 0
		err := run(func(context.Context, *Tx) error { calls++; return nil })
		restore()
		if err != nil || calls != 1 || pending() != 0 {
			t.Fatalf("%s after two forced 40001: err=%v calls=%d pending=%d", name, err, calls, pending())
		}
	}
}

func TestTransactionOwnerIsSetAndLoggedOnCommitFailurePostgres(t *testing.T) {
	store := openTransactionFailureTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	conn, err := store.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var original string
	if err := conn.QueryRow(ctx, "SHOW application_name").Scan(&original); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	var tagged string
	err = runInTxOn(ctx, "", conn, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(ctx context.Context, tx *Tx) error {
		if err := tx.QueryRow(ctx, "SHOW application_name").Scan(&tagged); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
CREATE TEMP TABLE tx_owner_probe (id integer);
CREATE FUNCTION pg_temp.fail_tx_owner_probe() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'test commit failure' USING ERRCODE = '40001';
END
$$;
CREATE CONSTRAINT TRIGGER fail_commit AFTER INSERT ON tx_owner_probe
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION pg_temp.fail_tx_owner_probe();
INSERT INTO tx_owner_probe VALUES (1)`)
		return err
	})
	if !isSerializationFailure(err) {
		t.Fatalf("expected serialization failure at commit, got %v", err)
	}
	const owner = "db.TestTransactionOwnerIsSetAndLoggedOnCommitFailurePostgres"
	if !strings.HasPrefix(tagged, owner) {
		t.Fatalf("transaction application_name = %q, want prefix %q", tagged, owner)
	}
	if got := logs.String(); !strings.Contains(got, `"tx_owner":"`+owner) ||
		!strings.Contains(got, `"stage":"commit"`) || !strings.Contains(got, `"sqlstate":"40001"`) {
		t.Fatalf("commit warning lacks transaction attribution: %s", got)
	}
	var restored string
	if err := conn.QueryRow(ctx, "SHOW application_name").Scan(&restored); err != nil || restored != original {
		t.Fatalf("application_name after rollback = %q, want %q, error %v", restored, original, err)
	}
}
