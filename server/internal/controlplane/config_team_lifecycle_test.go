package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

func TestConfigStatusFollowsTheReplacedAssignment(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	owner, member := "cfg43_publish_owner_"+suffix, "cfg43_publish_member_"+suffix
	teamTag := fmt.Sprintf("%x", sha256.Sum256([]byte(t.Name())))[:10]
	teamID, environmentID, machineID := "cfg43-publish-"+teamTag, "cfg43_publish_env_"+suffix, "cfg43_publish_machine_"+suffix
	cleanupConfigTeamLifecycleFixture(t, store, []string{owner, member}, []string{teamID}, []string{environmentID}, []string{machineID})
	for _, user := range []string{owner, member} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, user, "workos_"+user, user+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO paperboat.teams (team_id,owner_account,generation) VALUES ($1,$2,1)`, []any{teamID, owner}},
		{`INSERT INTO paperboat.team_members (team_id,account_id,membership_generation,role,active) VALUES ($1,$2,1,'member',true)`, []any{teamID, member}},
		{`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, []any{environmentID, "workspace_" + suffix, member}},
		{`INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,seat_state) VALUES ($1,$2,$3,'linux','unknown','/workspace','occupied')`, []any{machineID, member, environmentID}},
	}
	for _, statement := range statements {
		if _, err := store.SQL().ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 9, 12, 13, 0, 0, 0, time.UTC)
	privateKey := ed25519.NewKeyFromSeed([]byte(strings.Repeat("p", ed25519.SeedSize)))
	signer, err := mint.New([]mint.Key{{ID: "config-publish-test", PrivateKey: privateKey}}, "config-publish-test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	enrollment := NewEnrollmentService(store, signer, audit.NewWriter(store), "https://api.example.test", "config-publication-encryption-key")
	enrollment.clock = func() time.Time { return now }
	grant, err := enrollment.Issue(ctx, member, "publish-enrollment-01", environmentID, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	helperPrivate := enrollmentTestPrivateKey(environmentID)
	identity, err := enrollment.Exchange(ctx, grant.Credential, helperPrivate.Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	assignments := NewConfigAssignmentService(store, audit.NewWriter(store), "warning-publish")
	assignments.SetRepositoryResolver(testConfigRepositoryResolver())
	repository, err := assignments.ConnectRepository(ctx, member, "github", "publish-repository", "")
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := assignConfigTestProjection(assignments, ctx, member, machineID, repository.ID, ConfigModePullOnly, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	machine, err := store.Queries().GetCanonicalMachineForEnvironment(ctx, environmentID)
	if err != nil {
		t.Fatal(err)
	}
	statuses := NewConfigStatusService(store, enrollment, 10)
	statuses.clock = func() time.Time { return now }
	report := ConfigStatusReport{State: "healthy", Mode: assignment.Mode, RepositoryID: assignment.RepositoryID.String, AssignmentID: assignment.ID,
		EnvironmentID: assignment.EnvironmentID, MachineID: assignment.MachineID, InstallationGeneration: machine.InstallationGeneration, WarningRevision: assignment.WarningRevision.String,
		PolicyRevision: "policy-1", SyncRevision: 1, LastPublishedRevision: "published-1", UpdatedAt: now}
	record := func(operation string) error {
		body := []byte(`{}`)
		digest := sha256.Sum256(body)
		claims := HelperProofClaims{HelperID: identity.HelperID, EnvironmentID: environmentID,
			OperationID: operation, Nonce: proofTestNonce(), Method: "POST", Path: "/v1/config/status", BodySHA256: base64.RawURLEncoding.EncodeToString(digest[:]), IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
		payload, _ := json.Marshal(claims)
		proof, _ := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(helperPrivate, payload))})
		return statuses.Record(ctx, identity.Credential, proof, body, "POST", "/v1/config/status", report)
	}
	if err := record("publish-status-01"); err != nil {
		t.Fatal(err)
	}
	// Replacement assignments retain the environment's monotonic history.
	replacement, err := assignConfigTestProjection(assignments, ctx, member, machineID, repository.ID, ConfigModePushOnly, "", assignment.Version)
	if err != nil {
		t.Fatal(err)
	}
	floor, err := store.Queries().GetControlConfigSyncRevision(ctx, dbsqlc.GetControlConfigSyncRevisionParams{EnvironmentID: environmentID, AssignmentID: replacement.ID, MachineID: identity.MachineID, InstallationGeneration: 1})
	if err != nil || floor != report.SyncRevision {
		t.Fatalf("replacement sync revision floor=%d want=%d error=%v", floor, report.SyncRevision, err)
	}
	// The replacement keeps the assignment's id; a report still describing the replaced configuration
	// (its mode) is rejected.
	oldAssignment, oldMode := report.AssignmentID, report.Mode
	if replacement.ID != oldAssignment || oldMode == ConfigModePushOnly {
		t.Fatalf("fixture: replacement id %s old %s mode %s", replacement.ID, oldAssignment, oldMode)
	}
	report.AssignmentID, report.Mode, report.SyncRevision = replacement.ID, ConfigModePushOnly, floor+1
	report.LastPublishedRevision = "personal-replacement-publication"
	if err := record("publish-status-replacement"); err != nil {
		t.Fatalf("current replacement status rejected: %v", err)
	}
	report.AssignmentID, report.Mode = oldAssignment, oldMode
	report.SyncRevision++
	if err := record("publish-status-old-assignment"); !errors.Is(err, ErrConfigStatusInvalid) {
		t.Fatalf("old assignment accepted: %v", err)
	}
	report.AssignmentID, report.Mode = replacement.ID, ConfigModePushOnly
	report.SyncRevision = floor
	if err := record("publish-status-old-revision"); !errors.Is(err, ErrConfigStatusStale) {
		t.Fatalf("old sync revision accepted: %v", err)
	}
	report.SyncRevision = floor + 2
	report.InstallationGeneration = 2
	if err := record("publish-status-wrong-generation"); !errors.Is(err, ErrConfigStatusInvalid) {
		t.Fatalf("wrong installation accepted: %v", err)
	}
	var gotAssignment string
	var gotRevision int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT assignment_id,sync_revision FROM paperboat.control_config_sync_statuses WHERE environment_id=$1`, environmentID).Scan(&gotAssignment, &gotRevision); err != nil || gotAssignment != replacement.ID || gotRevision != floor+1 {
		t.Fatalf("denied status changed current binding/revision: %v", err)
	}
}

func cleanupConfigTeamLifecycleFixture(t *testing.T, store *db.DB, users, teams, environments, machines []string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tx, err := store.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer tx.Rollback()
		statements := []struct {
			query string
			args  []any
		}{
			{`ALTER TABLE paperboat.audit_events DISABLE TRIGGER audit_events_append_only`, nil},
			{`DELETE FROM paperboat.audit_events WHERE actor_user_id=ANY($1::text[]) OR resource_id=ANY($2::text[]) OR resource_id=ANY($3::text[]) OR resource_id=ANY($4::text[])`, []any{users, teams, environments, machines}},
			{`DELETE FROM paperboat.control_config_sync_statuses WHERE environment_id=ANY($1::text[])`, []any{environments}},
			{`DELETE FROM paperboat.control_config_assignments WHERE environment_id=ANY($1::text[])`, []any{environments}},
			{`DELETE FROM paperboat.billing_workspaces WHERE team_id=ANY($1::text[])`, []any{teams}},
			{`DELETE FROM paperboat.workspace_policies WHERE team_id=ANY($1::text[])`, []any{teams}},
			{`DELETE FROM paperboat.workspace_policies WHERE owner_account=ANY($1::text[])`, []any{users}},
			{`DELETE FROM paperboat.user_machines WHERE id=ANY($1::text[])`, []any{machines}},
			{`DELETE FROM paperboat.teams WHERE team_id=ANY($1::text[])`, []any{teams}},
			{`DELETE FROM paperboat.control_environments WHERE id=ANY($1::text[])`, []any{environments}},
			{`DELETE FROM paperboat.control_config_repositories WHERE owner_user_id=ANY($1::text[])`, []any{users}},
			{`DELETE FROM paperboat.team_operations WHERE account_id=ANY($1::text[])`, []any{users}},
			{`DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, []any{users}},
			{`ALTER TABLE paperboat.audit_events ENABLE TRIGGER audit_events_append_only`, nil},
		}
		for _, statement := range statements {
			if _, err = tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
				t.Errorf("clean config team lifecycle fixture: %v", err)
				return
			}
		}
		if err = tx.Commit(); err != nil {
			t.Errorf("commit config team lifecycle cleanup: %v", err)
		}
	})
}
