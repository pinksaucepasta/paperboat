package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// A database restart or failover (a planned restart, a security patch, a replica promoted) drops every connection
// and refuses new ones for a few seconds (prod 2026-12-08, -10 and -13: 7 s and ~95 errors each time). rideOut
// waits that out the way Teleport's pgcommon.Retry does (lib/backend/pgbk/common/utils.go): it retries an attempt
// with capped exponential backoff and jitter while the attempt failed because the server could not be reached, for
// at most rideOutBudget and never past the caller's deadline. After that the error is returned as before.
var rideOutBudget = 10 * time.Second

const (
	rideOutFirstDelay = 50 * time.Millisecond
	rideOutMaxDelay   = time.Second
)

type rideOutKey struct{}

// ErrConnectionLost is in every error a call returns after the database connection was lost or could not be made
// and the ride-out did not recover it: the API answers it 503 database_busy with Retry-After.
var ErrConnectionLost = errors.New("database connection lost")

// errCommitUnknown marks a COMMIT whose outcome is unknown: the connection broke after it was sent, so the server
// may have committed. Such a transaction is never replayed.
var errCommitUnknown = fmt.Errorf("the commit may have reached the database: %w", ErrConnectionLost)

// errConnectionOpen marks a network-looking failure inside a transaction whose connection is still open (see
// onLiveConnection). It is never replayed.
var errConnectionOpen = errors.New("the database connection was still open")

// rideOut runs attempt, and runs it again while it fails with an error lostConnection classifies as retryable.
// replayable says attempt may run again even after its statements reached the server: a BEGIN, or a whole
// transaction that starts over (the server rolled back the one whose connection broke before COMMIT). Otherwise
// only a failed connect is retried, since a write that reached the server may have committed.
// A rideOut inside another runs attempt once: the outer one owns the budget. step names the work in the one log
// line a retried call writes.
func rideOut(ctx context.Context, step string, replayable bool, attempt func(context.Context) error) error {
	if ctx.Value(rideOutKey{}) != nil {
		return attempt(ctx)
	}
	inner := context.WithValue(ctx, rideOutKey{}, true)
	start, delay := time.Now(), rideOutFirstDelay
	for n := 1; ; n++ {
		err := attempt(inner)
		if err == nil || ctx.Err() != nil || !lostConnection(err, replayable) {
			logRideOut(ctx, step, n, start, err)
			return markLost(err)
		}
		wait := delay/2 + rand.N(delay/2+1)
		deadline, bounded := ctx.Deadline()
		if time.Since(start)+wait > rideOutBudget || bounded && time.Until(deadline) <= wait {
			logRideOut(ctx, step, n, start, err)
			return markLost(err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			logRideOut(ctx, step, n, start, err)
			return markLost(err)
		case <-timer.C:
		}
		delay = min(delay*2, rideOutMaxDelay)
	}
}

// markLost adds ErrConnectionLost to a lost-connection error the ride-out gives up on.
func markLost(err error) error {
	if lostConnection(err, true) {
		return fmt.Errorf("%w: %w", ErrConnectionLost, err)
	}
	return err
}

func logRideOut(ctx context.Context, step string, attempts int, start time.Time, err error) {
	if attempts == 1 {
		return
	}
	sqlstate := ""
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		sqlstate = pgErr.Code
	}
	slog.WarnContext(ctx, "database unreachable; retried", "step", step, "attempts", attempts,
		"recovered", err == nil, "waited_ms", time.Since(start).Milliseconds(), "sqlstate", sqlstate)
}

// lostConnection reports whether err means the server was unreachable rather than that it refused the work. Any
// call may retry a failed connect (it never had a connection); a replayable one may also retry the connection
// breaking afterwards: the server shutting down (57P01 admin_shutdown, 57P02 crash_shutdown, 57P03
// cannot_connect_now) or the socket closing. Like isSerializationFailure it follows only single-error wrapping, so a
// joined error (a failed cleanup, errCommitUnknown) is never retried.
//
// Unlike Teleport, a single statement does not trust pgconn.SafeToRetry: in pgx v5.9.2 a simple-protocol statement
// (every Exec without arguments, COMMIT too) whose connection breaks after it was sent reports "conn closed",
// which claims SafeToRetry (MultiResultReader.NextResult drops the read error, then reads a closed connection).
func lostConnection(err error, replayable bool) (lost bool) {
	defer func() {
		if recover() != nil {
			lost = false
		}
	}()
	for depth := 0; err != nil && depth < 32; depth++ {
		value := reflect.ValueOf(err)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			return false
		}
		switch e := err.(type) {
		case *pgconn.ConnectError:
			var pgErr *pgconn.PgError
			return !errors.As(e, &pgErr) || serverGoing(pgErr.Code) // not a refused login or a missing database
		case *pgconn.PgError:
			return replayable && serverGoing(e.Code)
		case *net.OpError:
			return replayable
		}
		if safe, ok := err.(interface{ SafeToRetry() bool }); ok && safe.SafeToRetry() {
			// pgx also says so when it did not send because the caller's context had ended: nothing was lost.
			return replayable && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return replayable
		}
		wrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapper.Unwrap()
	}
	return false
}

func serverGoing(code string) bool { return code == "57P01" || code == "57P02" || code == "57P03" }

// Pool is the request pool. Its statements ride out a database restart (rideOut): Begin and BeginTx retry every
// lost connection, since a transaction that never began did nothing; Exec, Query and QueryRow retry only a failed
// connect, before the statement had a connection. Transactions that start over as a whole retry in InTx and its
// siblings.
// Limit: a read already sent when its connection broke fails (503): alone it cannot be told from a write.
type Pool struct {
	*pgxpool.Pool
	// failFast runs each statement once: a read replica that stops answering is left for the primary
	// (RunReplicaLag takes it out of rotation) instead of holding reads for the budget.
	failFast bool
}

func (p *Pool) rideOut(ctx context.Context, step string, replayable bool, attempt func(context.Context) error) error {
	if p.failFast {
		return attempt(ctx)
	}
	return rideOut(ctx, step, replayable, attempt)
}

func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (tag pgconn.CommandTag, err error) {
	if Credential(ctx) != "" {
		err = p.asCredential(ctx, func(tx pgx.Tx) error {
			tag, err = tx.Exec(ctx, sql, args...)
			return err
		})
		return tag, err
	}
	err = p.rideOut(ctx, statementStep(sql), false, func(ctx context.Context) error {
		tag, err = p.Pool.Exec(ctx, sql, args...)
		return err
	})
	return tag, err
}

func (p *Pool) Query(ctx context.Context, sql string, args ...any) (rows pgx.Rows, err error) {
	if Credential(ctx) != "" {
		return p.queryAsCredential(ctx, sql, args)
	}
	err = p.rideOut(ctx, statementStep(sql), false, func(ctx context.Context) error {
		rows, err = p.Pool.Query(ctx, sql, args...)
		return err
	})
	return rows, err
}

func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return retriedRow{ctx: ctx, pool: p, sql: sql, args: args}
}

func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) { return p.BeginTx(ctx, pgx.TxOptions{}) }

func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (tx pgx.Tx, err error) {
	err = p.rideOut(ctx, "begin", true, func(ctx context.Context) error {
		tx, err = p.Pool.BeginTx(ctx, options)
		return err
	})
	if setup := credentialSetup(ctx); err == nil && setup != "" && options.BeginQuery == "" { // runInTxOn's has it already
		if _, err = tx.Exec(ctx, setup); err != nil {
			_ = rollbackFailedTx(tx)
			return nil, err
		}
	}
	return tx, err
}

type retriedRow struct {
	ctx  context.Context
	pool *Pool
	sql  string
	args []any
}

// Scan reruns the query only after a failed connect, so dest is untouched by the failed attempt.
func (r retriedRow) Scan(dest ...any) error {
	if Credential(r.ctx) != "" {
		return r.pool.asCredential(r.ctx, func(tx pgx.Tx) error { return tx.QueryRow(r.ctx, r.sql, r.args...).Scan(dest...) })
	}
	return r.pool.rideOut(r.ctx, statementStep(r.sql), false, func(ctx context.Context) error {
		return r.pool.Pool.QueryRow(ctx, r.sql, r.args...).Scan(dest...)
	})
}

// statementStep names a statement for the log: sqlc's query name, or the statement's first word.
func statementStep(sql string) string {
	if name, ok := strings.CutPrefix(sql, "-- name: "); ok {
		sql = name
	}
	if word, _, ok := strings.Cut(strings.TrimSpace(sql), " "); ok {
		return word
	}
	return strings.TrimSpace(sql)
}

// connector is database/sql's connector over the request pool. database/sql keeps no idle connections of its own
// here (stdlib.OpenDBFromPool), so every statement and transaction begins with Connect, which only acquires a pool
// connection and sends nothing: it rides out a restart like Pool.BeginTx.
type connector struct{ driver.Connector }

func (c connector) Connect(ctx context.Context) (conn driver.Conn, err error) {
	err = rideOut(ctx, "connect", true, func(ctx context.Context) error {
		conn, err = c.Connector.Connect(ctx)
		return err
	})
	if pgxConn, ok := conn.(*stdlib.Conn); ok {
		return sentOnceConn{pgxConn}, nil
	}
	return conn, err
}

// errStatementOutcomeUnknown replaces driver.ErrBadConn for a statement whose connection broke while it ran.
var errStatementOutcomeUnknown = fmt.Errorf("the statement may have taken effect: %w", ErrConnectionLost)

// sentOnceConn keeps database/sql from sending a statement twice. pgx's driver answers driver.ErrBadConn, which
// makes database/sql run the statement again on another connection, whenever pgconn.SafeToRetry holds, and
// SafeToRetry also holds after a no-argument statement was sent (see lostConnection): a write would land twice.
// Only a connection already closed before the statement is still reported as bad.
type sentOnceConn struct{ *stdlib.Conn }

func (c sentOnceConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	open := !c.Conn.Conn().IsClosed()
	setup := credentialSetup(ctx)
	own := open && setup != "" && c.alone()
	if own {
		if err := c.begin(ctx, setup); err != nil {
			return nil, sentOnce(ctx, open, err)
		}
	}
	result, err := c.Conn.ExecContext(ctx, query, args)
	if own {
		if ended := c.end(ctx); err == nil {
			err = ended
		}
	}
	return result, sentOnce(ctx, open, err)
}

func (c sentOnceConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	open := !c.Conn.Conn().IsClosed()
	setup := credentialSetup(ctx)
	own := open && setup != "" && c.alone()
	if own {
		if err := c.begin(ctx, setup); err != nil {
			return nil, sentOnce(ctx, open, err)
		}
	}
	rows, err := c.Conn.QueryContext(ctx, query, args)
	if err != nil {
		if own {
			_ = c.end(ctx)
		}
		return nil, sentOnce(ctx, open, err)
	}
	if own {
		return credentialDriverRows{Rows: rows.(*stdlib.Rows), end: func() error { return c.end(ctx) }}, nil
	}
	return rows, nil
}

// sentOnce is the error of a statement that ran on a connection open before it: never driver.ErrBadConn, and a
// lost connection carries ErrConnectionLost. pgx also answers ErrBadConn when the caller's context ended before it
// could send: the caller gets the context's error, as database/sql answers any cancelled statement.
func sentOnce(ctx context.Context, open bool, err error) error {
	switch {
	case !open || err == nil:
		return err
	case errors.Is(err, driver.ErrBadConn):
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errStatementOutcomeUnknown
	case lostConnection(err, true):
		return fmt.Errorf("%w: %w", ErrConnectionLost, err)
	}
	return err
}
