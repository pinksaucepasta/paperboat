package usermachines_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"os"
	"strings"
	"testing"
	"time"
)

// A live assignment keeps its id when its config changes, so what is recorded against it stays attached; a
// revoked one starts a new lifecycle with a new id.
func TestConfigAssignmentKeepsItsIDUntilRevokedPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN for isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	account, environment, machine, repository, assignment := "cfg_user_"+suffix, "cfg_env_"+suffix, "cfg_machine_"+suffix, "cfg_repo_"+suffix, "cfg_assignment_"+suffix
	execute := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for _, query := range []string{`DELETE FROM user_machines WHERE id=$1`, `DELETE FROM control_environments WHERE id=$2`, `DELETE FROM control_config_repositories WHERE owner_user_id=$3`, `DELETE FROM users WHERE id=$3`} {
			if _, err := store.SQL().ExecContext(clean, query+` AND $1::text<>'' AND $2::text<>'' AND $3::text<>''`, machine, environment, account); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	}()
	execute(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
	execute(`INSERT INTO control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$1,$2,'active')`, environment, account)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public := base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	execute(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,worker_generation,public_identity_key) VALUES($1,$2,$3,'config','linux','amd64','/workspace','online','occupied',true,1,1,$4)`, machine, account, environment, public)
	execute(`INSERT INTO control_config_repositories(id,owner_user_id,provider,external_ref,display_name,state) VALUES($1,$2,'github',$1,'owner/config','active')`, repository, account)
	execute(`INSERT INTO control_config_assignments(id,machine_id,environment_id,repository_id,consent_state,warning_revision,accepted_at,configuration_revision) VALUES($1,$2,$3,$4,'accepted','warning',now(),repeat('a',64))`, assignment, machine, environment, repository)
	var version int64
	var mode string
	var rules, bindings []byte
	if err := store.SQL().QueryRowContext(ctx, `SELECT version,mode,path_rules,repository_bindings FROM control_config_assignments WHERE id=$1`, assignment).Scan(&version, &mode, &rules, &bindings); err != nil {
		t.Fatal(err)
	}
	set := func(id string, revision string, expected int64) dbsqlc.ControlConfigAssignment {
		t.Helper()
		row, err := store.Queries().SetControlConfigAssignment(ctx, dbsqlc.SetControlConfigAssignmentParams{AssignmentID: id, EnvironmentID: environment, RepositoryID: sql.NullString{String: repository, Valid: true}, Mode: mode, ConsentState: "pending", WarningRevision: sql.NullString{String: "warning", Valid: true}, PathRules: rules, RepositoryBindings: bindings, ConfigurationRevision: revision, Source: "machine", Now: time.Now(), ExpectedVersion: expected})
		if err != nil {
			t.Fatalf("assigning config: %v", err)
		}
		return row
	}
	updated := set("cfg_candidate_"+suffix, strings.Repeat("b", 64), version)
	if updated.ID != assignment || updated.Version != version+1 {
		t.Fatalf("a config change replaced the assignment id: %s (want %s) version=%d", updated.ID, assignment, updated.Version)
	}
	execute(`UPDATE control_config_assignments SET revoked_at=now(), consent_state='revoked' WHERE id=$1`, assignment)
	if fresh := set("cfg_fresh_"+suffix, strings.Repeat("c", 64), updated.Version); fresh.ID != "cfg_fresh_"+suffix {
		t.Fatalf("a revoked assignment must start a new lifecycle: %s", fresh.ID)
	}
}
