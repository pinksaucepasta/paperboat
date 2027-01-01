package db

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func migrationTestStore(t *testing.T, variable string) (*DB, func(string, ...any)) {
	t.Helper()
	dsn := os.Getenv(variable)
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL in " + variable)
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
}

// An installation's database user is no superuser. A database that other migrations made is refused, not skipped as up to date.
func TestMigrateAnEmptyDatabaseAsItsOwner(t *testing.T) {
	store, exec := migrationTestStore(t, "PAPERBOAT_MIGRATION_TEST_DATABASE_DSN")
	ctx := t.Context()
	var occupied bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.users') IS NOT NULL`).Scan(&occupied); err != nil || occupied {
		t.Fatalf("requires an empty isolated database: occupied=%v error=%v", occupied, err)
	}
	for range 2 { // the second time there is nothing to do
		if err := Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.goose_db_version(version_id,is_applied) VALUES(1412,true)`)
	if err := Migrate(ctx, store); err == nil {
		t.Fatal("a database of another numbering counts as migrated")
	}
	exec(`DROP TABLE paperboat.goose_db_version`)
	if err := Migrate(ctx, store); err == nil {
		t.Fatal("tables without a history count as an empty database")
	}
}

// A new server's first migration has no earlier server beside it: stopping at the first post-deployment migration would start
// it without the tables that came later. With an account in the database it does stop there.
func TestPreDeployMigrationsAreAllOfThemInADatabaseNoServerUsed(t *testing.T) {
	store, exec := migrationTestStore(t, "PAPERBOAT_TEST_DATABASE_DSN")
	ctx := t.Context()
	real := migrationsFS
	t.Cleanup(func() { migrationsFS = real })
	next := fstest.MapFS{
		"migrations/00900_add.sql":  {Data: []byte("-- +goose Up\nCREATE TABLE paperboat.pre_deploy_probe(id text);\n")},
		"migrations/00901_drop.sql": {Data: []byte(postDeployMarker + "\n-- +goose Up\nDROP TABLE paperboat.pre_deploy_probe;\n")},
	}
	files := fstest.MapFS{}
	names, err := fs.Glob(real, migrationsDir+"/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		body, err := fs.ReadFile(real, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: body}
	}
	maps.Copy(files, next)
	migrateTo := func(what string, source fs.FS, migrate func(context.Context, *DB) error, want int64) {
		t.Helper()
		migrationsFS = source
		err := migrate(ctx, store)
		version, versionErr := DatabaseSchemaVersion(ctx, store)
		if err != nil || versionErr != nil || version != want {
			t.Fatalf("%s: version %d, %v, %v; want %d", what, version, err, versionErr, want)
		}
	}
	newest, _, err := ImageSchema()
	if err != nil {
		t.Fatal(err)
	}
	exec(`DROP SCHEMA IF EXISTS paperboat CASCADE`)
	migrateTo("a new database", files, MigratePreDeploy, 901)
	for name, used := range map[string]string{
		"an account": `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('user_1','subject_1','a@example.test','active')`,
		"an edition": `INSERT INTO paperboat.installation_edition(edition) VALUES('core')`,
	} {
		exec(`DROP SCHEMA paperboat CASCADE`)
		migrateTo("the release before", real, Migrate, newest)
		exec(used)
		migrateTo("before the switch, with "+name, files, MigratePreDeploy, 900)
		migrateTo("after the switch, with "+name, files, Migrate, 901)
	}
	exec(`DROP SCHEMA paperboat CASCADE`)
	migrateTo("the end", real, Migrate, newest)
}

// Rules the database keeps by itself, whatever the server writes.
func TestSchemaRefusesWhatTheServerMustNotWrite(t *testing.T) {
	store, _ := migrationTestStore(t, "PAPERBOAT_TEST_DATABASE_DSN")
	if err := Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	refused := func(what, code, query string, args ...any) {
		t.Helper()
		exec(`SAVEPOINT refused`)
		_, err := tx.ExecContext(t.Context(), query, args...)
		var failure *pgconn.PgError
		if !errors.As(err, &failure) || failure.Code != code {
			t.Errorf("%s: %v, want SQLSTATE %s", what, err, code)
		}
		exec(`ROLLBACK TO SAVEPOINT refused`)
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest(ARRAY['rule_from','rule_to']) u`)

	// Recordings are sealed to hybrid keys only.
	refused("a recording key of the size of X25519", "23514", `INSERT INTO paperboat.recording_keys(team_id,generation,public_key,signing_public_key,created_by)
 VALUES('personal:rule_from',1,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),'rule_from')`)

	// An actor is an operator or a user.
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,role) VALUES('operator_rule','operator-rule@example.test','not-a-hash','support')`)
	event := `INSERT INTO paperboat.audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata) VALUES($1,$2,'admin','support.operator_lookup','support_reference','rule','{}')`
	exec(event, "event_rule", "operator_rule")
	refused("an audit event of an unknown operator", "23503", event, "event_rule_unknown", "operator_missing")
	exec(`CREATE TABLE paperboat.rule_actor(actor text)`)
	exec(`CREATE TRIGGER rule_actor BEFORE INSERT ON paperboat.rule_actor FOR EACH ROW EXECUTE FUNCTION paperboat.check_named_operator_actor('actor')`)
	exec(`INSERT INTO paperboat.rule_actor(actor) VALUES('operator_rule'),('rule_from'),(NULL)`)
	refused("an unknown operator in a named column", "23503", `INSERT INTO paperboat.rule_actor(actor) VALUES('operator_missing')`)

	// A file request keeps the names of its machines after they are deleted.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES('rule-team','rule_from',1)`)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) SELECT u,u,u FROM unnest(ARRAY['rule_from','rule_to']) u`)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state)
 SELECT u,u,u,'name-of-'||replace(u,'_','-'),'linux','amd64','/w','online','occupied' FROM unnest(ARRAY['rule_from','rule_to']) u`)
	exec(`INSERT INTO paperboat.team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_manifest,file_count,total_bytes,status,decision_kind,policy_generation,expires_at)
 VALUES('rule_request','rule_request','rule-team','rule_from','rule_to','rule_from','rule_to','rule_request',repeat('a',64),decode(repeat('ab',64),'hex'),1,1,'completed','manual',1,now()+interval '1 hour')`)
	exec(`DELETE FROM paperboat.user_machines WHERE id IN ('rule_from','rule_to')`)
	var names string
	if err := tx.QueryRowContext(t.Context(), `SELECT source_machine_name||' '||destination_machine_name FROM paperboat.team_inbox_requests WHERE request_id='rule_request'`).Scan(&names); err != nil || names != "name-of-rule-from name-of-rule-to" {
		t.Errorf("the names of deleted machines: %q, %v", names, err)
	}
}
