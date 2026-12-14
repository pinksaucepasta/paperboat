package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type safeToRetryError struct{}

func (safeToRetryError) Error() string     { return "never sent" }
func (safeToRetryError) SafeToRetry() bool { return true }

// Only a failed connect is retried for a single statement; a whole transaction or a read also
// retries the server going away under it, and nothing retries an answer the server gave or an ambiguous commit.
func TestLostConnectionClassifiesWhatIsSafeToRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, refused := pgconn.Connect(ctx, "postgres://u@127.0.0.1:1/x_test?sslmode=disable&connect_timeout=2")
	var connectErr *pgconn.ConnectError
	if !errors.As(refused, &connectErr) {
		t.Fatalf("connect to a closed port: %T %v, want a ConnectError", refused, refused)
	}
	shutdown := &pgconn.PgError{Code: "57P01", Severity: "FATAL"}
	netErr := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for _, test := range []struct {
		name                string
		err                 error
		statement, replayed bool
	}{
		{"connect refused", refused, true, true},
		{"wrapped connect refused", fmt.Errorf("begin tx: %w", refused), true, true},
		{"claims never sent", safeToRetryError{}, false, true}, // pgx says so after sending too (lostConnection)
		{"admin shutdown", shutdown, false, true},
		{"crash shutdown", &pgconn.PgError{Code: "57P02"}, false, true},
		{"starting up", fmt.Errorf("load: %w", &pgconn.PgError{Code: "57P03"}), false, true},
		{"socket closed", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), false, true},
		{"eof", io.EOF, false, true},
		{"connection reset", netErr, false, true},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, false, false},
		{"unique violation", &pgconn.PgError{Code: "23505"}, false, false},
		{"statement timeout", &pgconn.PgError{Code: "57014"}, false, false},
		{"idle in transaction timeout", &pgconn.PgError{Code: "25P03", Severity: "FATAL"}, false, false},
		{"pool exhausted", context.DeadlineExceeded, false, false},
		{"callback error", errors.New("not found"), false, false},
		{"commit outcome unknown", fmt.Errorf("commit tx: %w: %w", errCommitUnknown, io.ErrUnexpectedEOF), false, false},
		{"network error on an open connection", fmt.Errorf("%w: %w", errConnectionOpen, io.ErrUnexpectedEOF), false, false},
		{"cleanup failure", &transactionCleanupFailure{operation: shutdown, rollback: syscall.EIO}, false, false},
		{"typed nil", typedNilPostgresError(), false, false},
		{"cyclic wrapper", cyclicTransactionErrorValue(), false, false},
		{"nil", nil, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := lostConnection(test.err, false); got != test.statement {
				t.Errorf("single statement: retried=%v, want %v", got, test.statement)
			}
			if got := lostConnection(test.err, true); got != test.replayed {
				t.Errorf("replayable: retried=%v, want %v", got, test.replayed)
			}
		})
	}
}

func TestRideOutRetriesUntilTheServerAnswers(t *testing.T) {
	attempts := 0
	err := rideOut(context.Background(), "test", true, func(context.Context) error {
		if attempts++; attempts < 4 {
			return io.ErrUnexpectedEOF
		}
		return nil
	})
	if err != nil || attempts != 4 {
		t.Fatalf("rideOut: attempts=%d err=%v, want 4 and success", attempts, err)
	}

	attempts = 0
	err = rideOut(context.Background(), "test", false, func(context.Context) error { attempts++; return io.ErrUnexpectedEOF })
	if !errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, ErrConnectionLost) || attempts != 1 {
		t.Fatalf("a statement that may have reached the server: attempts=%d err=%v, want one attempt marked ErrConnectionLost", attempts, err)
	}
}

// The total wait stays inside the budget and inside the caller's deadline, and the attempt's own error is returned.
func TestRideOutStopsAtItsBudgetAndTheDeadline(t *testing.T) {
	defer func(budget time.Duration) { rideOutBudget = budget }(rideOutBudget)
	rideOutBudget = 400 * time.Millisecond
	attempts, start := 0, time.Now()
	err := rideOut(context.Background(), "test", true, func(context.Context) error { attempts++; return io.EOF })
	// The last sleep is planned to end inside the budget; the slack covers a late timer on a loaded runner.
	if elapsed := time.Since(start); !errors.Is(err, io.EOF) || elapsed > rideOutBudget+100*time.Millisecond || attempts < 3 {
		t.Fatalf("budget: attempts=%d elapsed=%v err=%v, want >= 3 attempts within %v", attempts, elapsed, err, rideOutBudget)
	}

	rideOutBudget = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start = time.Now()
	err = rideOut(ctx, "test", true, func(context.Context) error { return io.EOF })
	if elapsed := time.Since(start); !errors.Is(err, io.EOF) || elapsed >= 400*time.Millisecond {
		t.Fatalf("deadline: elapsed=%v err=%v, want the attempt's own error by the 300ms deadline", elapsed, err)
	}
}

// A rideOut inside another (a BEGIN inside InTx) runs once and leaves the retry, and the budget, to the outer one.
func TestNestedRideOutRunsOnce(t *testing.T) {
	outer, inner := 0, 0
	err := rideOut(context.Background(), "outer", true, func(ctx context.Context) error {
		outer++
		return rideOut(ctx, "inner", true, func(context.Context) error {
			if inner++; inner < 3 {
				return io.EOF
			}
			return nil
		})
	})
	if err != nil || outer != 3 || inner != 3 {
		t.Fatalf("nested: outer=%d inner=%d err=%v, want 3 and 3", outer, inner, err)
	}
}

// The read replica's pool runs each statement once: a replica that stops answering fails fast and leaves reads to
// the primary, where the request pool waits out its budget.
func TestReplicaPoolFailsFast(t *testing.T) {
	defer func(budget time.Duration) { rideOutBudget = budget }(rideOutBudget)
	rideOutBudget = 2 * time.Second
	ctx := context.Background()
	raw, err := pgxpool.New(ctx, "postgres://u@127.0.0.1:1/x_test?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var one int
	start := time.Now()
	err = (&Pool{Pool: raw, failFast: true}).QueryRow(ctx, `SELECT 1`).Scan(&one)
	var connectErr *pgconn.ConnectError
	if !errors.As(err, &connectErr) || time.Since(start) > time.Second {
		t.Fatalf("replica pool: err=%v after %v, want a refused connect at once", err, time.Since(start))
	}
	start = time.Now()
	if err = (&Pool{Pool: raw}).QueryRow(ctx, `SELECT 1`).Scan(&one); !errors.As(err, &connectErr) || time.Since(start) < time.Second {
		t.Fatalf("request pool: err=%v after %v, want retries for most of the 2 s budget", err, time.Since(start))
	}
}
