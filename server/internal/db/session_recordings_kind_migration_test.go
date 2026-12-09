package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pressly/goose/v3"
)

// 559 adds the recording kind and exec fields with NOT VALID checks; 560 validates them over the rows already there,
// which become terminals.
func TestSessionRecordingsKindMigration(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_MIGRATION_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("empty isolated migration PostgreSQL DSN required")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var exists bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.users') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("requires empty isolated database: exists=%v error=%v", exists, err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA paperboat`)
	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err = goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 555); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('kind_owner','kind_owner','kind_owner@example.test','active')`)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES('kind-team','kind_owner',1)`)
	exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at)
 VALUES('rec_00000000-0000-4000-8000-000000000001','kind-team','m_1','prod','sess_1','rule',1,now())`)
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 559); err != nil {
		t.Fatal(err)
	}
	const rowAfter = `SELECT kind='terminal' AND command_sealed IS NULL AND run_as IS NULL AND exit_code IS NULL FROM paperboat.session_recordings`
	const checks = `SELECT count(*)=4 AND bool_and(convalidated = $1) FROM pg_constraint WHERE conrelid='paperboat.session_recordings'::regclass AND conname IN
  ('session_recordings_kind_check','session_recordings_command_sealed_check','session_recordings_run_as_check','session_recordings_exec_fields_check')`
	verify := func(step int, validated bool) {
		t.Helper()
		var row, constraints bool
		if err := store.SQL().QueryRowContext(ctx, rowAfter).Scan(&row); err != nil || !row {
			t.Fatalf("existing row after %d: ok=%v error=%v", step, row, err)
		}
		if err := store.SQL().QueryRowContext(ctx, checks, validated).Scan(&constraints); err != nil || !constraints {
			t.Fatalf("constraints after %d (validated=%v): ok=%v error=%v", step, validated, constraints, err)
		}
	}
	verify(559, false)
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 560); err != nil {
		t.Fatal(err)
	}
	verify(560, true)
	exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,kind,command_sealed,run_as,exit_code)
 VALUES('rec_00000000-0000-4000-8000-000000000002','kind-team','m_1','prod','op_12345678','rule',1,now(),'exec','\x01','deploy',-1)`)
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.session_recordings SET exit_code=0 WHERE kind='terminal'`); err == nil {
		t.Fatal("a terminal recording took an exit code")
	}
}
