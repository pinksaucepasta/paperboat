package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// A console start saves what the machine worked out, accepted, and asks no machine when the control plane would refuse it.
func TestStartSyncSavesTheMachinesPlanForItsOwner(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	owner, other, env, machine := "css_a_"+suffix, "css_b_"+suffix, "css_env_"+suffix, "css_machine_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, other} {
		exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$1,$2,'active')`, user, user+"@example.test")
	}
	exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3) ON CONFLICT (id) DO UPDATE SET owner_user_id=EXCLUDED.owner_user_id, desired_state='active'`, env, "workspace_"+suffix, owner)
	exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root) VALUES ($1,$2,$3,'laptop','linux','arm64','/workspace')`, machine, owner, env)
	service := NewConfigAssignmentService(store, audit.NewWriter(store), "warning-1")
	service.SetRepositoryResolver(ConfigRepositoryResolverFunc(func(ctx context.Context, user, provider, id string) (ConfigRepositoryConnection, error) {
		connection, err := testConfigRepositoryResolver().ResolveConfigRepository(ctx, user, provider, id)
		connection.CredentialCapability = "provider_user_repository"
		return connection, err
	}))
	repository, err := service.ConnectRepository(ctx, owner, "github", "123", "dotfiles")
	if err != nil {
		t.Fatal(err)
	}
	access := NewConfigRepositoryAccessService(store, nil, ConfigRepositoryAccessIssuerFuncs{
		Issue: func(context.Context, string, string, string, string) (ScopedRepositoryCredential, error) {
			return ScopedRepositoryCredential{Token: "private-fixture-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
		},
		ReadSharedWithToken: func(_ context.Context, token, _, _ string) (*configsync.SharedFile, error) {
			if token != "private-fixture-token" {
				t.Errorf("token = %q", token)
			}
			return &configsync.SharedFile{Revision: "head", Content: "{}"}, nil
		},
	}, "")
	revision := strings.Repeat("a", 64)
	var asked []configsync.PlanRequest
	answer := func(mode configsync.AssignmentMode) func(context.Context, configsync.PlanRequest) (configsync.Plan, error) {
		return func(_ context.Context, request configsync.PlanRequest) (configsync.Plan, error) {
			asked = append(asked, request)
			return configsync.Plan{Revision: revision, Mode: mode}, nil
		}
	}
	valid := SyncStart{RepositoryID: repository.ID, WarningRevision: "warning-1"}
	for name, tc := range map[string]struct {
		user string
		in   SyncStart
		want error
	}{
		"someone else":          {other, valid, ErrAssignmentForbidden},
		"an old warning":        {owner, SyncStart{RepositoryID: repository.ID, WarningRevision: "warning-0"}, ErrAssignmentConflict},
		"changed meanwhile":     {owner, SyncStart{RepositoryID: repository.ID, WarningRevision: "warning-1", ExpectedVersion: 4}, ErrAssignmentConflict},
		"no such direction":     {owner, SyncStart{RepositoryID: repository.ID, WarningRevision: "warning-1", Mode: "sideways"}, ErrAssignmentInvalid},
		"no rule to follow":     {owner, SyncStart{WarningRevision: "warning-1"}, ErrAssignmentInvalid},
		"an unknown repository": {owner, SyncStart{RepositoryID: "cfgrepo_none", WarningRevision: "warning-1"}, ErrAssignmentForbidden},
	} {
		if _, err := service.StartSync(ctx, access, tc.user, machine, tc.in, answer(configsync.ModeBidirectional)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("the machine was asked: %+v", asked)
	}
	wantWarning := "Anyone who can open this repository can read the synced files, old versions included."
	if facts, err := service.Warning(ctx, owner, machine); err != nil || facts.Revision != "warning-1" || facts.Text != wantWarning {
		t.Fatalf("warning before the first start = %+v, %v", facts, err)
	}

	started, err := service.StartSync(ctx, access, owner, machine, valid, answer(configsync.ModeBidirectional))
	if err != nil || started.ConsentState != "accepted" || started.Mode != ConfigModeBidirectional || started.ConfigurationRevision != revision || started.RepositoryID.String != repository.ID || started.PushRepositoryID.String != repository.ID || started.Source != ConfigSourceMachine {
		t.Fatalf("started = %+v, %v", started, err)
	}
	if len(asked) != 1 || asked[0].MachineName != "laptop" || asked[0].RepositoryID != repository.ID || asked[0].SharedConfig == nil || asked[0].SharedConfig.Content != "{}" {
		t.Fatalf("asked %+v", asked)
	}
	turn := valid
	turn.Mode, turn.ExpectedVersion = ConfigModePullOnly, started.Version
	if _, err := service.StartSync(ctx, access, owner, machine, turn, answer(configsync.ModeBidirectional)); !errors.Is(err, ErrConfigSyncPlanInvalid) {
		t.Fatalf("a plan for another direction: %v", err)
	}
	turned, err := service.StartSync(ctx, access, owner, machine, turn, answer(configsync.ModePullOnly))
	if err != nil || turned.Mode != ConfigModePullOnly || turned.PushRepositoryID.Valid || turned.ConsentState != "accepted" {
		t.Fatalf("turned = %+v, %v", turned, err)
	}
	var events int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND actor_user_id=$2 AND event_type IN ('config.assigned','config.sync_allowed')`, env, owner).Scan(&events); err != nil || events != 4 {
		t.Fatalf("activity events = %d, %v", events, err)
	}
}
