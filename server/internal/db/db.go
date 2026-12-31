// Package db wraps the PostgreSQL connection pools and transactions the server uses. InTx runs a
// function in a SERIALIZABLE transaction and retries serialization failures, so callers must be
// idempotent; Direct provides connections for session state such as advisory locks. It also holds the
// embedded migrations and small shared tables for observations, replicas and proof nonces.
package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

type DB struct {
	sealer
	observer *queryObserver
	pool     *Pool
	// direct carries session state (see Direct); it is never used for ordinary queries.
	direct *pgxpool.Pool
	// replica is this region's read replica, nil when none is configured (see ReadPool).
	replica *replicaState
	sql     *sql.DB
	q       *dbsqlc.Queries
	// migrationConfig opens the migrations' own pool on the direct DSN (no statement or lock timeouts).
	migrationConfig *pgxpool.Config

	serializable  transactionCounters
	readCommitted transactionCounters
}

type transactionCounters struct {
	calls     atomic.Uint64
	attempts  atomic.Uint64
	retries   atomic.Uint64
	exhausted atomic.Uint64
}

type TransactionStats struct {
	Calls     uint64 `json:"calls"`
	Attempts  uint64 `json:"attempts"`
	Retries   uint64 `json:"retries"`
	Exhausted uint64 `json:"exhausted"`
}

type TransactionSnapshot struct {
	Serializable  TransactionStats `json:"serializable"`
	ReadCommitted TransactionStats `json:"read_committed"`
}

type Tx struct {
	sealer
	tx pgx.Tx
	q  *dbsqlc.Queries
}

// directMaxConns is the direct pool's default bound (config.Database.DirectMaxConns): session state holds one
// connection each (the LISTENs of the machine events, the mint keys, the peer policy and the maintenance switch, the worker
// leader, a team identity sync, a break-glass step, each address reconcile, each change of a certificate record, each InTxUnderSessionLock transaction), so it
// stays small.
const directMaxConns = 7

func Open(cfg config.Database) (*DB, error) {
	if cfg.Driver != "postgres" && cfg.Driver != "pgx" {
		return nil, fmt.Errorf("unsupported database driver %q: postgres is required for first release", cfg.Driver)
	}
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, errors.New("database dsn is required")
	}
	observer := &queryObserver{}
	poolConfig, err := newPoolConfig(cfg, cfg.DSN, cmp.Or(cfg.MaxConns, 20), observer)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	if !cfg.SendsStartupParams() {
		// Behind a transaction-pooling PgBouncer a named prepared statement lives on one server connection and the
		// next query may run on another (prepared statement "stmtcache_..." does not exist). Cache only the
		// described column types; each execution is an unnamed statement, which any backend accepts.
		poolConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	}
	poolConfig.ConnConfig.Tracer = boundedAcquire{queryObserver: observer, timeout: cmp.Or(cfg.AcquireTimeout, 3*time.Second), nested: newNestedAcquires()}
	directConfig, err := newPoolConfig(cfg, cmp.Or(strings.TrimSpace(cfg.DirectDSN), cfg.DSN), cmp.Or(cfg.DirectMaxConns, directMaxConns), observer)
	if err != nil {
		return nil, fmt.Errorf("parse postgres direct dsn: %w", err)
	}
	// Migrations (index builds, table rewrites) run longer than any request; their pool has no time bounds, so the
	// timeouts that the role defaults or startup parameters set are cleared on every migration connection.
	migrationConfig := directConfig.Copy()
	migrationConfig.MaxConns = migrationConns
	migrationConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET statement_timeout = 0; SET lock_timeout = 0; SET idle_in_transaction_session_timeout = 0`)
		return err
	}
	// A failed lookup keeps the configured sizes: a database that is down now must not keep the server from starting.
	if usable, err := usableConnections(directConfig.ConnConfig); err != nil {
		slog.Warn("database connection limit unknown; the configured pool sizes stay", "request_connections", poolConfig.MaxConns, "direct_connections", directConfig.MaxConns, "error", err)
	} else {
		poolConfig.MaxConns, directConfig.MaxConns = fitPoolSizes(poolConfig.MaxConns, directConfig.MaxConns, usable)
	}
	raw, err := pgxpool.NewWithConfig(context.Background(), poolConfig)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	direct, err := pgxpool.NewWithConfig(context.Background(), directConfig)
	if err != nil {
		raw.Close()
		return nil, fmt.Errorf("open direct postgres: %w", err)
	}
	pool := &Pool{Pool: raw}
	// As stdlib.OpenDBFromPool, with Connect riding out a restart: the pool owns the idle connections.
	sqlDB := sql.OpenDB(connector{stdlib.GetPoolConnector(raw)})
	sqlDB.SetMaxIdleConns(0)
	d := &DB{observer: observer, pool: pool, direct: direct, sql: sqlDB, q: dbsqlc.New(pool), migrationConfig: migrationConfig}
	observer.serverGone = d.resetPools
	if dsn := strings.TrimSpace(cfg.ReplicaDSN); dsn != "" {
		replicaConfig, err := newPoolConfig(cfg, dsn, cmp.Or(cfg.MaxConns, 20), observer)
		if err == nil {
			replicaConfig.ConnConfig.DefaultQueryExecMode = poolConfig.ConnConfig.DefaultQueryExecMode
			replicaConfig.ConnConfig.Tracer = poolConfig.ConnConfig.Tracer
			var replica *pgxpool.Pool
			if replica, err = pgxpool.NewWithConfig(context.Background(), replicaConfig); err == nil {
				d.replica = &replicaState{pool: &Pool{Pool: replica, failFast: true}}
			}
		}
		if err != nil {
			_ = d.Close()
			return nil, fmt.Errorf("open postgres read replica: %w", err)
		}
	}
	return d, nil
}

// RolloutInstances is the most servers that can hold connections at once: pbh's upgrade runs the serving one, the new
// one and a migration (helper/internal/containers/server_upgrade.go), with one to spare.
const RolloutInstances = 4

// migrationConns is the migration pool's size: Migrate holds one connection for its lock and runs on the other, so one
// would wait for itself forever (it opens only at start, but counts against the limit while it does).
const migrationConns = 2

// usableConnections is the server's max_connections minus the ones reserved for superusers.
func usableConnections(cfg *pgx.ConnConfig) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)
	var usable int
	err = conn.QueryRow(ctx, `SELECT current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int`).Scan(&usable)
	return usable, err
}

// fitPoolSizes shrinks the request and direct pools until RolloutInstances servers, each at its pools' peak plus the
// migration pool, fit in usable connections (2026-11-20: 4 x 26 = 104 > 97 on prod's max_connections of 100). The
// direct pool, which holds session state, keeps its size unless it is more than half the budget.
func fitPoolSizes(request, direct int32, usable int) (int32, int32) {
	budget := int32(max(usable/RolloutInstances-migrationConns, 2))
	if request+direct <= budget {
		return request, direct
	}
	direct = max(min(direct, budget/2), 1)
	return max(budget-direct, 1), direct
}

// newPoolConfig parses dsn for a pool. Its connections start with the session settings unless cfg says the role
// defaults provide them.
func newPoolConfig(cfg config.Database, dsn string, maxConns int32, observer *queryObserver) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if cfg.SendsStartupParams() {
		// A timeout the DSN names wins over the default but not over cfg (CI's test DSN raises statement_timeout
		// for its shared server); search_path and jit always apply.
		dsnMayOverride := map[string]bool{
			"statement_timeout":                   cfg.StatementTimeout == 0,
			"lock_timeout":                        cfg.LockTimeout == 0,
			"idle_in_transaction_session_timeout": cfg.IdleInTransactionTimeout == 0,
		}
		for name, value := range sessionSettings(cfg) {
			if _, named := poolConfig.ConnConfig.RuntimeParams[name]; named && dsnMayOverride[name] {
				continue
			}
			poolConfig.ConnConfig.RuntimeParams[name] = value
		}
	}
	poolConfig.MaxConnLifetime = 30 * time.Minute
	// A rollout keeps up to two retired servers draining beside the active one (and a rollback adds a fourth): each
	// opened up to MaxConns+DirectMaxConns = 27 connections at peak, held 30 minutes by pgx's default idle time, so four
	// instances (104) exceed prod's max_connections of 100 (97 after the 3 reserved). Idle connections go after 2 minutes, and
	// Open sizes the pools with fitPoolSizes so RolloutInstances servers fit whatever the limit is.
	poolConfig.MaxConnIdleTime = 2 * time.Minute
	poolConfig.MaxConns = maxConns
	poolConfig.ConnConfig.Tracer = observer
	return poolConfig, nil
}

// sessionSettings is the one list of settings every connection runs with. Open sends them as startup parameters
// and db-role-defaults stores them as role defaults, so the two cannot drift apart.
func sessionSettings(cfg config.Database) map[string]string {
	settings := map[string]string{
		"search_path": "paperboat",
		// JIT compilation costs ~1 s on a query like the machine inventory's (plpgsql lateral calls inflate its estimated
		// cost past jit_above_cost) and never pays off for this OLTP workload: the same statement runs in ~18 ms without it.
		"jit": "off",
	}
	for name, value := range map[string]time.Duration{
		"statement_timeout":                   cmp.Or(cfg.StatementTimeout, 30*time.Second),
		"lock_timeout":                        cmp.Or(cfg.LockTimeout, 10*time.Second),
		"idle_in_transaction_session_timeout": cmp.Or(cfg.IdleInTransactionTimeout, 60*time.Second),
	} {
		settings[name] = strconv.FormatInt(value.Milliseconds(), 10)
	}
	return settings
}

// SetRoleDefaults stores the session settings as defaults of the connecting role, so connections through a pooler
// that rejects startup parameters run with them too. It runs on the direct pool and needs no schema.
func (d *DB) SetRoleDefaults(ctx context.Context, cfg config.Database) error {
	settings := sessionSettings(cfg)
	tx, err := d.direct.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin role defaults: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		// Names are constants and values are constants or whole milliseconds, so neither needs quoting.
		if _, err := tx.Exec(ctx, fmt.Sprintf("ALTER ROLE CURRENT_USER SET %s = '%s'", name, settings[name])); err != nil {
			return errors.Join(fmt.Errorf("set role default %s: %w", name, err), tx.Rollback(ctx))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit role defaults: %w", err)
	}
	return nil
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	sqlErr := d.sql.Close()
	d.pool.Close()
	d.direct.Close()
	if d.replica != nil {
		d.replica.pool.Close()
	}
	return sqlErr
}

// WarmPool opens n connections at once and runs one statement on each, then returns them idle: a freshly started
// server otherwise opens its connections (and prepares every statement per connection) while the first burst of
// real requests waits for it (2026-11-12 server swap: first answers 1.7-2.0 s against 150-700 ms in steady state).
func (d *DB) WarmPool(ctx context.Context, n int) error {
	if d == nil || d.pool == nil {
		return errors.New("database is not open")
	}
	n = min(n, int(d.pool.Config().MaxConns))
	ctx = context.WithValue(ctx, manyConnectionsKey{}, true)
	held := make([]*pgxpool.Conn, 0, n)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range n { // each Acquire finds the earlier ones busy, so it opens a new connection
		conn, err := d.pool.Acquire(ctx)
		if err != nil {
			return fmt.Errorf("open warm connection: %w", err)
		}
		held = append(held, conn)
		if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
			return fmt.Errorf("warm connection: %w", err)
		}
	}
	return nil
}

func (d *DB) Ping(ctx context.Context) error {
	if d == nil || d.sql == nil {
		return errors.New("database is not open")
	}
	return d.pool.Ping(ctx)
}

func (d *DB) SQL() *sql.DB {
	if d == nil {
		return nil
	}
	return d.sql
}

func (d *DB) Queries() *dbsqlc.Queries {
	if d == nil {
		return nil
	}
	return d.q
}

// Pool is the request pool; its statements ride out a database restart (see Pool).
func (d *DB) Pool() *Pool {
	if d == nil {
		return nil
	}
	return d.pool
}

// Direct is the pool for session state: a session advisory lock (pg_try_advisory_lock, pg_advisory_lock and their
// unlocks) and LISTEN must stay on one connection from acquire to release, and migrations need it too. Behind a
// transaction-pooling PgBouncer the unlock or the LISTEN would run on another backend, so the lock leaks and no
// notification arrives. Transaction-scoped locks (pg_advisory_xact_lock) and everything else use Pool or SQL.
func (d *DB) Direct() *pgxpool.Pool {
	if d == nil {
		return nil
	}
	return d.direct
}

// resetPools drops every idle connection once one broke after sending (the server shut down or failed over): the
// others died with it, and each would otherwise fail its next statement after sending it, too late to retry
// (pgxpool.Pool.Reset is meant for exactly this). Connections in use close when released.
func (d *DB) resetPools() {
	d.pool.Reset()
	d.direct.Reset()
	if d.replica != nil {
		d.replica.pool.Reset()
	}
}

func (d *DB) TransactionStats() TransactionSnapshot {
	if d == nil {
		return TransactionSnapshot{}
	}
	return TransactionSnapshot{
		Serializable:  d.serializable.snapshot(),
		ReadCommitted: d.readCommitted.snapshot(),
	}
}

// InTx runs fn inside a SERIALIZABLE transaction. Because serializable
// isolation can abort concurrent transactions with a serialization failure
// (40001) or deadlock (40P01), fn may be retried from a clean transaction, so fn
// must be pure database work: no external calls, no work committed outside tx, and
// every variable it fills from outside is reset at its start. A closure that cannot
// be replayed uses InTxOnce.
//
// A transaction whose connection broke before COMMIT is replayed the same way while the database restarts
// (rideOut); one whose COMMIT may have reached the server is not.
func (d *DB) InTx(ctx context.Context, fn func(context.Context, *Tx) error) error {
	d.serializable.calls.Add(1)
	return rideOut(ctx, txStep(fn), true, func(ctx context.Context) error {
		attempts := 0
		err := retrySerializable(ctx, func() error {
			attempts++
			d.serializable.attempts.Add(1)
			if attempts > 1 {
				d.serializable.retries.Add(1)
			}
			return d.runInTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable}, fn)
		})
		if attempts >= serializableAttempts && isSerializationFailure(err) {
			d.serializable.exhausted.Add(1)
		}
		return err
	})
}

func txStep(fn func(context.Context, *Tx) error) string {
	return transactionOwner(reflect.ValueOf(fn).Pointer())
}

// InTxOnce is InTx without replay, for a closure that does work outside its transaction (a remote call, a
// separately committed write) and is retried by its caller instead: a 40001 or 40P01, or a connection lost after
// BEGIN, is returned as is.
func (d *DB) InTxOnce(ctx context.Context, fn func(context.Context, *Tx) error) error {
	d.serializable.calls.Add(1)
	d.serializable.attempts.Add(1)
	return d.runInTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable}, fn)
}

// serializationFaults is how many upcoming serializable transactions fail at their start with the error PostgreSQL
// gives the loser of a serialization race (40001). It is for tests only (F21-157): it proves that every caller
// replays such a failure. Nothing sets it in production.
var serializationFaults atomic.Int64

// commitFaults is how many upcoming serializable transactions run their whole closure and then fail at commit with
// 40001, as PostgreSQL fails the loser of a race it detects only at commit. Tests only: it proves a replayed closure
// starts from the state before the first attempt (no duplicated rows, no stale results).
var commitFaults atomic.Int64

var errInjectedCommit = &pgconn.PgError{Code: "40001", Message: "injected serialization failure at commit"}

func injectedCommitFailure() bool {
	for {
		pending := commitFaults.Load()
		if pending <= 0 {
			return false
		}
		if commitFaults.CompareAndSwap(pending, pending-1) {
			return true
		}
	}
}

func injectedSerializationFailure() error {
	for {
		pending := serializationFaults.Load()
		if pending <= 0 {
			return nil
		}
		if serializationFaults.CompareAndSwap(pending, pending-1) {
			return &pgconn.PgError{Code: "40001", Message: "injected serialization failure"}
		}
	}
}

// IsSerializationFailure reports whether err is (or wraps, through single-error wrapping only) a PostgreSQL
// serialization failure or deadlock, the errors RetrySerializable replays. A caller that maps database errors into
// its own type must let these through unchanged, or its transaction is never replayed.
func IsSerializationFailure(err error) bool { return isSerializationFailure(err) }

// serializableAttempts bounds how often a serializable transaction is replayed after a
// serialization failure (40001) or deadlock (40P01).
const serializableAttempts = 10

// RetrySerializable runs attempt, which must open, use and finish its own serializable transaction (for code
// that uses BeginSerializable), and replays it from scratch after a serialization failure or deadlock, with
// bounded jittered backoff. Without it, one transient conflict (two servers overlapping during a rollout, a
// concurrent write) becomes a 503 and the client backs off for minutes. attempt must be safe to replay.
func RetrySerializable(ctx context.Context, attempt func() error) error {
	owner := transactionOwner(reflect.ValueOf(attempt).Pointer())
	return retrySerializable(ctx, func() error {
		err := attempt()
		logTransactionConflict(ctx, owner, "attempt", err)
		return err
	})
}

// A serializable transaction takes its snapshot with its first statement, before it waits for any row lock. When the
// lock holder then updates that row (every debit updates its workspace's usage period), the waiter is certain to fail
// with 40001, so N writers of one hot row need up to N rounds and the attempt budget runs out. From the
// queuedReplayAttempt-th attempt on, replays therefore take turns: each starts after the one before it finished.
// First attempts and the first replay never queue. The wait for a turn is bounded, so a replay stuck behind a lock
// (or a transaction replayed inside another's turn) never holds anyone up for good.
const (
	queuedReplayAttempt = 3
	replayTurnWait      = 5 * time.Second
)

var replayTurn = make(chan struct{}, 1)

func inReplayTurn(ctx context.Context, n int, attempt func() error) error {
	if n < queuedReplayAttempt {
		return attempt()
	}
	wait := time.NewTimer(replayTurnWait)
	defer wait.Stop()
	select {
	case replayTurn <- struct{}{}:
		defer func() { <-replayTurn }()
	case <-wait.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	// select picks at random among ready cases, so a free turn can win over an ended ctx: never replay then.
	if err := ctx.Err(); err != nil {
		return err
	}
	return attempt()
}

func retrySerializable(ctx context.Context, attempt func() error) error {
	for n := 1; ; n++ {
		err := inReplayTurn(ctx, n, attempt)
		if err == nil || n >= serializableAttempts || !isSerializationFailure(err) {
			return err
		}
		// Exponential jitter prevents synchronized workers from repeatedly
		// colliding on the same serializable rows. The delay remains bounded.
		backoff := 5 * time.Millisecond << min(n-1, 5)
		if backoff > 200*time.Millisecond {
			backoff = 200 * time.Millisecond
		}
		half := backoff / 2
		jitter := time.Duration(time.Now().UnixNano() % int64(half+1))
		timer := time.NewTimer(half + jitter)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// lockTimeoutAttempts bounds how often RetryLockTimeout runs its attempt.
const lockTimeoutAttempts = 3

// RetryLockTimeout runs attempt, one statement or whole transaction that is safe to replay, again when a lock wait in
// it ran past lock_timeout (55P03): a burst of callers queued on one lock, not a fault. The failed wait already took
// the whole bound, so the replay starts at once; it never starts after ctx ended.
func RetryLockTimeout(ctx context.Context, attempt func() error) error {
	for n := 1; ; n++ {
		err := attempt()
		var pgErr *pgconn.PgError
		if n >= lockTimeoutAttempts || ctx.Err() != nil || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			return err
		}
	}
}

// serializableSetup is run first in every serializable transaction. A sequential scan takes a predicate lock on
// the whole table (PostgreSQL docs, Serializable Isolation), and the planner picks one for every small table, which
// most of ours are; every concurrent write to such a table then conflicts with the transaction. Index scans lock
// only the rows and pages they read.
const serializableSetup = `SET LOCAL enable_seqscan TO off`

// BeginSerializable starts a serializable database/sql transaction with the same setup as InTx, for code that
// manages its own transaction. Prefer InTx; otherwise wrap the whole transaction in RetrySerializable.
// Limit: a connection lost mid-transaction is not replayed here (only the connect is); it fails (503).
func BeginSerializable(ctx context.Context, database *sql.DB) (*sql.Tx, error) {
	if err := injectedSerializationFailure(); err != nil {
		return nil, err
	}
	tx, err := database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	caller, _, _, _ := runtime.Caller(1)
	if _, err := tx.ExecContext(ctx, serializableSetup+"; "+transactionApplicationName(transactionOwner(caller))); err != nil {
		return nil, errors.Join(fmt.Errorf("set up serializable transaction: %w", err), tx.Rollback())
	}
	return tx, nil
}

// InReadOnlySnapshot runs reads that must agree with each other in one repeatable-read, read-only transaction.
// It takes no row locks and no serializable predicate locks, so frequently polled reads cannot become the
// pivot of another transaction's serialization failure. Never use it to decide a write. fn is replayed from a
// clean transaction when the connection breaks under it (rideOut), so every variable it fills from outside is reset
// at its start.
func (d *DB) InReadOnlySnapshot(ctx context.Context, fn func(context.Context, *Tx) error) error {
	return rideOut(ctx, txStep(fn), true, func(ctx context.Context) error {
		return d.runInTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
	})
}

// InReadOnlySnapshotKeepingPlans is InReadOnlySnapshot for a large query with optional parameters. PostgreSQL plans such a query
// again on every call, because a plan made for the values looks cheaper: the machine list took 9 ms to plan and 1.5 ms to run,
// the largest load on the database in a busy hour. Here every connection plans it once.
func (d *DB) InReadOnlySnapshotKeepingPlans(ctx context.Context, fn func(context.Context, *Tx) error) error {
	return rideOut(ctx, txStep(fn), true, func(ctx context.Context) error {
		return d.runInTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, BeginQuery: "SET LOCAL plan_cache_mode TO force_generic_plan"}, fn)
	})
}

// InReadCommittedTx is for bounded work-queue claims that use FOR UPDATE SKIP
// LOCKED and explicit row versions. Serializable predicate locking conflicts
// with concurrent skip-locked claimers even when their committed rows are
// disjoint; read committed preserves the row-lock contract for that pattern.
// It is also for a transaction whose every decision rests on rows it locks (the runtime attach): concurrent
// transactions over disjoint rows then never abort each other on predicate locks.
func (d *DB) InReadCommittedTx(ctx context.Context, fn func(context.Context, *Tx) error) error {
	d.readCommitted.calls.Add(1)
	return rideOut(ctx, txStep(fn), true, func(ctx context.Context) error { return d.inReadCommittedTx(ctx, fn) })
}

func (d *DB) inReadCommittedTx(ctx context.Context, fn func(context.Context, *Tx) error) error {
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		d.readCommitted.attempts.Add(1)
		err := d.runInTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
		if err == nil || attempt >= maxAttempts || !isSerializationFailure(err) {
			if attempt >= maxAttempts && isSerializationFailure(err) {
				d.readCommitted.exhausted.Add(1)
			}
			return err
		}
		timer := time.NewTimer(time.Duration(attempt) * 5 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
			d.readCommitted.retries.Add(1)
		}
	}
}

func (c *transactionCounters) snapshot() TransactionStats {
	return TransactionStats{
		Calls:     c.calls.Load(),
		Attempts:  c.attempts.Load(),
		Retries:   c.retries.Load(),
		Exhausted: c.exhausted.Load(),
	}
}

// isSerializationFailure reports whether err is a Postgres serialization
// failure (40001), a deadlock (40P01) or an exhausted predicate-lock pool (53200 whose hint names
// max_pred_locks_per_transaction, 2026-11-19: it cleared within seconds and failed a revoke) — all safe to retry.
func predicateLocksExhausted(e *pgconn.PgError) bool {
	return e.Code == "53200" && strings.Contains(e.Hint, "max_pred_locks_per_transaction")
}

func isSerializationFailure(err error) (retryable bool) {
	defer func() {
		if recover() != nil {
			retryable = false
		}
	}()
	for depth := 0; err != nil && depth < 32; depth++ {
		value := reflect.ValueOf(err)
		switch value.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
			if value.IsNil() {
				return false
			}
		}
		if pgErr, ok := err.(*pgconn.PgError); ok {
			return pgErr.Code == "40001" || pgErr.Code == "40P01" || predicateLocksExhausted(pgErr)
		}
		if _, joined := err.(interface{ Unwrap() []error }); joined {
			return false
		}
		wrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapper.Unwrap()
	}
	return false
}

// Failed rollback leaves cleanup unconfirmed. Retain both failures without
// formatting the callback's potentially private error or authorizing a retry.
type transactionCleanupFailure struct {
	operation error
	rollback  error
}

func (*transactionCleanupFailure) Error() string { return "database transaction cleanup failed" }
func (e *transactionCleanupFailure) Unwrap() []error {
	return []error{e.operation, e.rollback}
}

// rollbackTimeout bounds the rollback of a failed transaction, which does not use the request's context.
const rollbackTimeout = 5 * time.Second

// rollbackFailedTx ends a transaction whose callback failed. The request's context is not used: a canceled or
// timed-out request is exactly when callbacks fail, and a rollback under that context fails too, destroying a
// healthy connection and hiding the callback's error behind transactionCleanupFailure (101 edge 503s with a
// connLockError, 2026-10-23..26). A connection already closed needs no rollback: the server ended the transaction
// with its session, and nothing was committed, so the callback's own error stays the one reported.
func rollbackFailedTx(tx pgx.Tx) error {
	closed := tx.Conn().IsClosed()
	ctx, cancel := context.WithTimeout(context.Background(), rollbackTimeout)
	defer cancel()
	if err := tx.Rollback(ctx); err != nil && !closed && !errors.Is(err, pgx.ErrTxClosed) {
		return err
	}
	return nil
}

func (d *DB) runInTx(ctx context.Context, options pgx.TxOptions, fn func(context.Context, *Tx) error) error {
	after := &afterTx{}
	defer after.run()
	return runInTxOn(context.WithValue(ctx, afterTxKey{}, after), d.sealer, d.pool, options, fn)
}

// txBeginner is a pool or one held connection.
type txBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func runInTxOn(ctx context.Context, sealer sealer, conn txBeginner, options pgx.TxOptions, fn func(context.Context, *Tx) error) error {
	if options.IsoLevel == pgx.Serializable {
		if err := injectedSerializationFailure(); err != nil {
			return err
		}
	}
	owner := transactionOwner(reflect.ValueOf(fn).Pointer())
	// BEGIN and the setup are one message: a round trip of its own held the connection of every transaction longer.
	begin := options
	begin.BeginQuery = strings.TrimSpace("begin isolation level "+string(options.IsoLevel)+" "+string(options.AccessMode)) +
		"; SET LOCAL search_path TO paperboat; " + transactionApplicationName(owner)
	if options.IsoLevel == pgx.Serializable {
		begin.BeginQuery += "; " + serializableSetup
	}
	if options.BeginQuery != "" { // more setup of the caller's
		begin.BeginQuery += "; " + options.BeginQuery
	}
	if setup := credentialSetup(ctx); setup != "" {
		begin.BeginQuery += "; " + setup
	}
	tx, err := conn.BeginTx(ctx, begin)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	wrapped := &Tx{sealer: sealer, tx: tx, q: dbsqlc.New(tx)}
	if err := fn(ctx, wrapped); err != nil {
		err = onLiveConnection(tx, err)
		if rollbackErr := rollbackFailedTx(tx); rollbackErr != nil {
			return &transactionCleanupFailure{operation: err, rollback: rollbackErr}
		}
		return err
	}
	if options.IsoLevel == pgx.Serializable && injectedCommitFailure() {
		if rollbackErr := rollbackFailedTx(tx); rollbackErr != nil {
			return &transactionCleanupFailure{operation: errInjectedCommit, rollback: rollbackErr}
		}
		return errInjectedCommit
	}
	// A connection that broke before COMMIT was sent rolled the transaction back; one that breaks after may have
	// committed, whatever the error claims (see lostConnection).
	sendable := !tx.Conn().IsClosed()
	if err := tx.Commit(ctx); err != nil {
		logTransactionConflict(ctx, owner, "commit", err)
		if sendable && options.AccessMode != pgx.ReadOnly && lostConnection(err, true) {
			return fmt.Errorf("commit tx: %w: %w", errCommitUnknown, err)
		}
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// onLiveConnection marks a failure that looks like a lost connection while the transaction's connection is still
// open (pgconn closes it on every broken read or write): it came from elsewhere (an EOF or network error of other
// work, a misused connection), so the transaction is not replayed for it.
func onLiveConnection(tx pgx.Tx, err error) error {
	if !tx.Conn().IsClosed() && lostConnection(err, true) {
		return fmt.Errorf("%w: %w", errConnectionOpen, err)
	}
	return err
}

func transactionOwner(pc uintptr) string {
	if fn := runtime.FuncForPC(pc); fn != nil {
		name := fn.Name()
		return name[strings.LastIndexByte(name, '/')+1:]
	}
	return "unknown"
}

// SET LOCAL preserves when PostgreSQL takes the first snapshot and resets the
// label when the transaction ends, including on connections reused by a pooler.
func transactionApplicationName(owner string) string {
	return "SET LOCAL application_name TO '" + strings.ReplaceAll(owner, "'", "''") + "'"
}

// PostgreSQL can report just COMMIT. Record the callback owner even when a
// retry succeeds, without logging statement text or PostgreSQL error details.
func logTransactionConflict(ctx context.Context, owner, stage string, err error) {
	if isSerializationFailure(err) {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr != nil {
			slog.WarnContext(ctx, "postgres transaction conflict", "tx_owner", owner, "stage", stage, "sqlstate", pgErr.Code)
		}
	}
}

func (tx *Tx) Queries() *dbsqlc.Queries {
	if tx == nil {
		return nil
	}
	return tx.q
}

func (tx *Tx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return tx.tx.Exec(ctx, query, args...)
}

func (tx *Tx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return tx.tx.QueryRow(ctx, query, args...)
}

func (tx *Tx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return tx.tx.Query(ctx, query, args...)
}

// SendBatch sends the statements in one round trip; they run in order, each seeing what the ones before it did.
func (tx *Tx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return tx.tx.SendBatch(ctx, batch)
}

// InjectSerializationFailures makes the next n serializable transactions fail with 40001 and returns how many are
// still pending and a restore function.
func InjectSerializationFailures(n int) (remaining func() int, restore func()) {
	serializationFaults.Store(int64(n))
	return func() int { return int(serializationFaults.Load()) }, func() { serializationFaults.Store(0) }
}

// InjectCommitSerializationFailures makes the next n serializable transactions fail at commit with 40001.
func InjectCommitSerializationFailures(n int) (restore func()) {
	commitFaults.Store(int64(n))
	return func() { commitFaults.Store(0) }
}
