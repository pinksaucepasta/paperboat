package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"slices"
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
var embeddedMigrations embed.FS

// migrationsFS is where migrations are read; a test puts its own after the real ones.
var migrationsFS fs.FS = embeddedMigrations

const migrationsDir = "migrations"

// postDeployMarker on a migration's first line makes it a post-deployment migration: a canary or rollout applies only
// the migrations before the first pending one (MigratePreDeploy), and the full Migrate after the promote runs the rest.
// GitLab's post-deployment migrations: https://docs.gitlab.com/development/database/post_deployment_migrations/
const postDeployMarker = "-- +paperboat post-deploy"

// Migrate applies every pending migration, post-deployment ones included.
func Migrate(ctx context.Context, d *DB) error { return migrate(ctx, d, false) }

// MigratePreDeploy applies pending migrations up to, not including, the first post-deployment one. A database no server
// ever used gets them all: no earlier server reads it, and this server needs the tables that came after.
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
	slices.Sort(postDeploy) // the files come in the order of their names: 1006 before 571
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
	if err := checkHistory(ctx, migrations); err != nil {
		return err
	}
	if preDeployOnly {
		used, err := everUsed(ctx, conn)
		if err != nil {
			return fmt.Errorf("check whether a server used the database: %w", err)
		}
		preDeployOnly = used
	}
	for failures := 0; ; {
		if preDeployOnly {
			version, err := goose.GetDBVersionContext(ctx, migrations)
			if err != nil {
				return fmt.Errorf("read migration version: %w", err)
			}
			if post, err := postDeployPending(migrationsFS, version); err != nil || post {
				return err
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

// everUsed reports whether a server ever ran on the database: it records its edition before it serves, and an older one has accounts.
func everUsed(ctx context.Context, conn *sql.Conn) (bool, error) {
	for _, table := range []string{"paperboat.users", "paperboat.installation_edition"} {
		var used bool
		if err := conn.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&used); err != nil {
			return false, err
		}
		if !used {
			continue
		}
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+`)`).Scan(&used); err != nil || used {
			return used, err
		}
	}
	return false, nil
}

// checkHistory refuses a database whose tables no migration here made: goose would take the versions of another numbering for
// these and skip every migration up to them.
func checkHistory(ctx context.Context, database *sql.DB) error {
	var tables, history bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS (
  SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname='paperboat' AND c.relkind IN ('r','p','v','m','S') AND c.relname NOT LIKE 'goose_db_version%'
), to_regclass('paperboat.goose_db_version') IS NOT NULL`).Scan(&tables, &history); err != nil {
		return fmt.Errorf("check existing schema objects: %w", err)
	}
	var applied, foreign bool
	if history {
		// shortcut: the earlier numbering went past 1000 and no such database has fewer; ends when this one comes near.
		if err := database.QueryRowContext(ctx, `SELECT COALESCE(bool_or(version_id = 1), false), COALESCE(max(version_id) > 1000, false)
FROM paperboat.goose_db_version WHERE is_applied`).Scan(&applied, &foreign); err != nil {
			return fmt.Errorf("read migration history: %w", err)
		}
	}
	if tables && !applied || foreign {
		return fmt.Errorf("the migrations here did not make this database: use an empty one, or restore a backup of this version")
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
