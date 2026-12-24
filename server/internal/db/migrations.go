package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const migrationsDir = "migrations"

// postDeployMarker on a migration's first line makes it a post-deployment migration: a canary or rollout applies only
// the migrations before the first pending one (MigratePreDeploy), and the full Migrate after the promote runs the rest.
// GitLab's post-deployment migrations: https://docs.gitlab.com/development/database/post_deployment_migrations/
const postDeployMarker = "-- +paperboat post-deploy"

// Migrate applies every pending migration, post-deployment ones included.
func Migrate(ctx context.Context, d *DB) error { return migrate(ctx, d, false) }

// MigratePreDeploy applies pending migrations up to, not including, the first post-deployment one. On a database no server ever
// used it applies them all: nothing reads what they drop, and the first server needs the ones behind them.
func MigratePreDeploy(ctx context.Context, d *DB) error { return migrate(ctx, d, true) }

// ImageSchema is what this binary knows of the schema: its newest embedded migration, and which embedded migrations
// are post-deployment ones (a server older than one of those must not run after it).
func ImageSchema() (newest int64, postDeploy []int64, err error) {
	names, err := fs.Glob(migrationsFS, migrationsDir+"/*.sql")
	if err != nil {
		return 0, nil, err
	}
	for _, name := range names {
		prefix, _, _ := strings.Cut(strings.TrimPrefix(name, migrationsDir+"/"), "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			return 0, nil, fmt.Errorf("migration %s has no numeric version", name)
		}
		newest = max(newest, version)
		body, err := fs.ReadFile(migrationsFS, name)
		if err != nil {
			return 0, nil, err
		}
		if strings.HasPrefix(string(body), postDeployMarker) {
			postDeploy = append(postDeploy, version)
		}
	}
	return newest, postDeploy, nil
}

// DatabaseSchemaVersion is the newest migration applied to the database, 0 before the first one. It only reads.
func DatabaseSchemaVersion(ctx context.Context, d *DB) (int64, error) {
	var exists bool
	if err := d.Direct().QueryRow(ctx, `SELECT to_regclass('paperboat.goose_db_version') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return 0, err
	}
	var version int64
	err := d.Direct().QueryRow(ctx, `SELECT COALESCE(max(version_id), 0) FROM paperboat.goose_db_version WHERE is_applied`).Scan(&version)
	return version, err
}

// postDeployPending is true when the next migration after version is a post-deployment migration.
func postDeployPending(fsys fs.FS, version int64) (bool, error) {
	migrations, err := goose.CollectMigrations(migrationsDir, version, goose.MaxVersion)
	if err != nil || len(migrations) == 0 {
		if errors.Is(err, goose.ErrNoMigrationFiles) {
			err = nil
		}
		return false, err
	}
	body, err := fs.ReadFile(fsys, migrations[0].Source)
	if err != nil {
		return false, fmt.Errorf("read migration %d: %w", migrations[0].Version, err)
	}
	return strings.HasPrefix(string(body), postDeployMarker), nil
}

func migrate(ctx context.Context, d *DB, preDeployOnly bool) error {
	if err := d.Direct().Ping(ctx); err != nil {
		return fmt.Errorf("ping direct database: %w", err)
	}
	// Migrations run on their own pool, on the direct DSN: the migration lock below is a session lock, and the
	// request statement timeout would cut index builds. Lock waits stay short.
	migrationConfig := d.migrationConfig.Copy()
	// Reset on every checkout: a migration's SET must not change the next one's budget.
	migrationConfig.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		_, err := conn.Exec(ctx, `SET lock_timeout = '5s'`)
		return err == nil, err
	}
	migrationPool, err := pgxpool.NewWithConfig(ctx, migrationConfig)
	if err != nil {
		return fmt.Errorf("open migration pool: %w", err)
	}
	defer migrationPool.Close()
	migrations := stdlib.OpenDBFromPool(migrationPool)
	defer migrations.Close()
	conn, err := migrations.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer conn.Close()
	if err := acquireMigrationLock(ctx, conn); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockKey())
	if _, err := conn.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS paperboat`); err != nil {
		return fmt.Errorf("ensure paperboat schema: %w", err)
	}

	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set migration dialect: %w", err)
	}
	if err := checkBaselineHistory(ctx, migrations); err != nil {
		return err
	}
	for failures := 0; ; {
		if preDeployOnly {
			version, err := goose.GetDBVersionContext(ctx, migrations)
			if err != nil {
				return fmt.Errorf("read migration version: %w", err)
			}
			post, err := postDeployPending(migrationsFS, version)
			if err != nil {
				return err
			}
			if post {
				if used, err := everUsed(ctx, migrations); err != nil || used {
					return err
				}
				preDeployOnly = false
			}
		}
		err := goose.UpByOneContext(ctx, migrations, migrationsDir)
		if errors.Is(err, goose.ErrNoNextVersion) {
			break
		}
		if err == nil {
			failures = 0
			continue
		}
		if !retryableMigrationError(err) || failures == 3 {
			return fmt.Errorf("run migrations: %w", err)
		}
		delay := time.Second << failures
		failures++
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait to retry migration: %w", ctx.Err())
		case <-timer.C:
		}
	}
	return nil
}

// everUsed reports whether a server ever ran on the database: it records its edition before it serves, and older ones have users.
// A first install that broke off in the middle has neither.
func everUsed(ctx context.Context, from interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (used bool, err error) {
	var recorded bool
	err = from.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users), to_regclass('paperboat.installation_edition') IS NOT NULL`).Scan(&used, &recorded)
	if err == nil && !used && recorded {
		err = from.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.installation_edition)`).Scan(&used)
	}
	if err != nil {
		return false, fmt.Errorf("check whether a server used the database: %w", err)
	}
	return used, nil
}

// This pre-release baseline is only for an empty database. Old migration
// histories must not be mistaken for the new version 1.
func checkBaselineHistory(ctx context.Context, database *sql.DB) error {
	var baselineApplied, existingObjects, historyApplied, baselineObjects bool
	err := database.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM paperboat.goose_db_version
  WHERE version_id = 1 AND is_applied
), EXISTS (
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname='paperboat' AND c.relkind IN ('r','p','v','m','S')
    AND c.relname <> 'goose_db_version'
), (
  SELECT EXISTS (
    SELECT 1 FROM paperboat.goose_db_version
    WHERE version_id > 0 AND is_applied
  )
), (
  to_regclass('paperboat.tunnel_platform_certificate_targets') IS NOT NULL
  AND to_regclass('paperboat.peer_endpoint_enrollment_requests') IS NOT NULL
  AND to_regclass('paperboat.user_machine_access_sessions_revocation_expiry') IS NOT NULL
  AND to_regclass('paperboat.cli_refresh_tokens_session') IS NOT NULL
  AND to_regclass('paperboat.user_machine_terminal_session_operations_pending_created') IS NOT NULL
)`).Scan(&baselineApplied, &existingObjects, &historyApplied, &baselineObjects)
	if err != nil {
		// Goose has not initialized the version table on a fresh database.
		var historyExists bool
		if checkErr := database.QueryRowContext(ctx, `SELECT to_regclass('paperboat.goose_db_version') IS NOT NULL`).Scan(&historyExists); checkErr != nil {
			return fmt.Errorf("check migration history: %w", checkErr)
		}
		if historyExists {
			return fmt.Errorf("read migration history: %w", err)
		}
		if err := database.QueryRowContext(ctx, `SELECT EXISTS (
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname='paperboat' AND c.relkind IN ('r','p','v','m','S')
)`).Scan(&existingObjects); err != nil {
			return fmt.Errorf("check existing schema objects: %w", err)
		}
	}
	if (existingObjects || historyApplied) && (!baselineApplied || !baselineObjects) {
		return fmt.Errorf("database predates baseline 1: restore it from backup or replace it with a fresh database before running migrations")
	}
	return nil
}

func migrationLockKey() int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte("paperboat-server:migrations"))
	return int64(hash.Sum64())
}

// Retry PostgreSQL lock contention, never ambiguous network or other SQL failures.
func retryableMigrationError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "40P01")
}

// A blocking pg_advisory_lock SELECT retains a snapshot while it waits, which
// can block CREATE INDEX CONCURRENTLY in the runner that holds the lock.
func acquireMigrationLock(ctx context.Context, conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, migrationLockKey()).Scan(&locked); err != nil {
			return err
		}
		if locked {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
