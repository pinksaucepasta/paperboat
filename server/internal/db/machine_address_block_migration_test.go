package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pressly/goose/v3"
)

// 565 moves machine addresses to the block 127.100.1.1 .. 127.100.127.254 (slots 257..32766); 566 gives every lease
// outside it a new slot from the allocator and keeps the ones inside; 567 validates the check.
func TestMachineAddressBlockMigration(t *testing.T) {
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
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`CREATE SCHEMA paperboat`)
	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err = goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 564); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('blk','blk','blk@example.test','active')`)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state,desired_version,applied_state,applied_version,created_at,updated_at)
 SELECT 'blk_e'||g,'blk_e'||g,'blk','active',1,'ready',1,now(),now() FROM generate_series(1,4) g`)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
 SELECT 'blk_m'||g,'blk','blk_e'||g,'m-'||g,'linux','amd64','/w','online','occupied',true FROM generate_series(1,4) g`)
	// Old numbering: m1 at 127.100.0.2, m2 in the machine block, m3 and m4 in the agentless block.
	exec(`INSERT INTO paperboat.control_sync_leases(account_id,machine_id,address_slot) VALUES
 ('blk','blk_m1',2),('blk','blk_m2',257),('blk','blk_m3',40000),('blk','blk_m4',32769)`)
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 567); err != nil {
		t.Fatal(err)
	}
	var slots string
	if err = store.SQL().QueryRowContext(ctx, `SELECT string_agg(machine_id||'='||address_slot, ' ' ORDER BY machine_id) FROM paperboat.control_sync_leases`).Scan(&slots); err != nil {
		t.Fatal(err)
	}
	if want := "blk_m1=258 blk_m2=257 blk_m3=259 blk_m4=260"; slots != want {
		t.Fatalf("leases after 567: %s, want %s", slots, want)
	}
	var validated bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT convalidated FROM pg_constraint WHERE conname='control_sync_leases_address_slot_check'`).Scan(&validated); err != nil || !validated {
		t.Fatalf("check validated=%v error=%v", validated, err)
	}
}
