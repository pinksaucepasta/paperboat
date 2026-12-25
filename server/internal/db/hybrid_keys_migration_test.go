package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pressly/goose/v3"
)

// 1030 to 1033 take only keys of the hybrid size, 1034 removes what the X25519 keys sealed and 1035 validates, which
// fails if a row of the old size stayed. An account without its old vault can make a new one.
func TestHybridKeysMigration(t *testing.T) {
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
	exec := func(query string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA paperboat`)
	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err = goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 1029); err != nil {
		t.Fatal(err)
	}
	const digest = `'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'`
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('old_owner','old_owner','old_owner@example.test','active')`)
	exec(`INSERT INTO paperboat.environment_password_vaults(account_id,generation,document_id,envelope) VALUES('old_owner',1,` + digest + `,'old')`)
	exec(`INSERT INTO paperboat.environment_vault_scopes(workspace_id,owner_kind,owner_id,machine_id,key_epoch,revision,document_id,envelope,writer_public)
 VALUES('personal','personal','old_owner','',1,1,` + digest + `,'old',decode(repeat('01',32),'hex'))`)
	exec(`INSERT INTO paperboat.recording_keys(team_id,generation,public_key,signing_public_key,created_by) VALUES('personal:old_owner',1,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),'old_owner')`)
	exec(`INSERT INTO paperboat.recording_key_grants(team_id,account_id,generation,recipient_sharing_public,sealed,granted_by) VALUES('personal:old_owner','old_owner',1,decode(repeat('01',32),'hex'),'old','old_owner')`)
	exec(`INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,key_sealed,name_sealed)
 VALUES('rec_00000000-0000-4000-8000-000000000001','personal:old_owner','m_1','prod','sess_1','rule',1,now(),decode(repeat('01',80),'hex'),'old')`)
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 1035); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.environment_password_vaults)+(SELECT count(*) FROM paperboat.environment_vault_scopes)
 +(SELECT count(*) FROM paperboat.environment_vault_account_configurations)+(SELECT count(*) FROM paperboat.recording_keys)+(SELECT count(*) FROM paperboat.recording_key_grants)
 +(SELECT count(*) FROM paperboat.session_recordings WHERE key_sealed IS NOT NULL OR name_sealed IS NOT NULL)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows sealed to old keys stayed, %v", left, err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.session_recordings`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("the recording's row did not stay listed: %d, %v", left, err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.recording_keys(team_id,generation,public_key,signing_public_key,created_by) VALUES('personal:old_owner',1,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),'old_owner')`); err == nil {
		t.Fatal("a key of the old size was accepted")
	}
}
