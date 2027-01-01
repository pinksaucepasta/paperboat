package tunnelv1

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestSharedTunnelManagementOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "tunnel_owner")
	member, _ := f.addAccount(t, "tunnel_member")
	team, tunnel := "team_"+f.suffix, "tun_shared_"+f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.createTunnel(t, owner, host, tunnel, "shared-tunnel")
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	// Team machine access is a paid-team capability (team_machine_bound_for requires
	// team_paid_entitled), so the team needs an active paid workspace, as in
	// workspace_integration_test.go.
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "team:"+team, team)
	t.Cleanup(func() {
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		exec(`DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, member)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, host, owner)
	teamstest.SetMachineAccess(t, f.database, team, host, "", "files")
	check := func(want bool) {
		t.Helper()
		account, shared, err := f.repository.ResolveManagementAccount(ctx, member, tunnel)
		if want {
			if err != nil || account != owner || !shared {
				t.Fatalf("shared resolution: %q %v %v", account, shared, err)
			}
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected denied, got %v", err)
		}
	}
	check(false)
	exec(`UPDATE paperboat.tunnels SET access_mode='private' WHERE id=$1`, tunnel)
	check(false) // Access to the machine's files is not tunnel management.
	teamstest.SetMachineAccess(t, f.database, team, host, "", "tunnel_manage")
	check(true)
	request := testRequest(false)
	request.Actor.AccountID = member
	request.Actor.ActorID = member
	scoped, mapped, shared, err := scopeTunnelManagement(ctx, f.repository, request, tunnel)
	if err != nil || !shared || mapped.Actor.AccountID != owner || mapped.Actor.ActorID != member {
		t.Fatalf("resource/actor mapping: %+v %v", mapped, err)
	}
	if _, err = f.repository.Get(scoped, mapped.Actor.AccountID, tunnel); err != nil {
		t.Fatal(err)
	}
	if err = f.database.InTx(scoped, authorizeTunnelManagementTx); err != nil {
		t.Fatal(err)
	}

	name := "shared-updated"
	patch := PatchRecord{OperationID: "op_shared_" + f.suffix, AuditEventID: "aud_shared_" + f.suffix, TunnelID: tunnel, AccountID: owner, Name: &name, ExpectedGeneration: 1, IdempotencyKey: "shared-patch", RequestHash: testHash(), ActorID: member, AuditActorID: member, ActorType: "user", CorrelationID: "shared-test", Now: f.now}
	result, err := f.repository.Patch(scoped, patch)
	if err != nil || result.Tunnel.Name != name || result.Tunnel.AccountID != owner {
		t.Fatalf("shared patch: %+v %v", result, err)
	}

	if path := os.Getenv("PAPERBOAT_SHARED_TUNNEL_FIXTURE"); path != "" {
		before, err := f.database.Queries().GetTunnelConfigGenerationV1(ctx, dbsqlc.GetTunnelConfigGenerationV1Params{TunnelID: tunnel, Generation: 2})
		if err != nil {
			t.Fatal(err)
		}
		paused, err := f.repository.Transition(scoped, StateRecord{OperationID: "op_pause_" + f.suffix, AuditEventID: "aud_pause_" + f.suffix, TunnelID: tunnel, AccountID: owner, DesiredState: DesiredPaused, ExpectedGeneration: 2, IdempotencyKey: "shared-pause", RequestHash: testHash(), ActorID: member, AuditActorID: member, ActorType: "user", CorrelationID: "shared-pause"})
		if err != nil {
			t.Fatal(err)
		}
		after, err := f.database.Queries().GetTunnelConfigGenerationV1(ctx, dbsqlc.GetTunnelConfigGenerationV1Params{TunnelID: tunnel, Generation: paused.Tunnel.Generation})
		if err != nil {
			t.Fatal(err)
		}
		if before.CreatedByActorID != member || after.CreatedByActorID != member {
			t.Fatal("shared config loses authenticated actor")
		}
		payload, err := json.Marshal(struct {
			Owner, Actor, Machine, Tunnel, Endpoint string
			Before, After                           json.RawMessage
		}{owner, member, host, tunnel, result.Tunnel.StableEndpointID, before.Snapshot, after.Snapshot})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, payload, 0600); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := f.repository.List(ctx, member, nil, 10)
	if err != nil || len(listed.Rows) != 1 || listed.Rows[0].ID != tunnel {
		t.Fatalf("shared list: %+v %v", listed, err)
	}
	teamstest.SetMachineAccess(t, f.database, team, host, "")
	if err = f.database.InTx(scoped, func(ctx context.Context, tx *db.Tx) error { return authorizeTunnelManagementTx(ctx, tx) }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale resolved authority survives revocation: %v", err)
	}
	if _, err = f.repository.Patch(scoped, patch); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked mutation replay: %v", err)
	}
	check(false)
	teamstest.SetMachineAccess(t, f.database, team, host, "", "tunnel_manage")
	exec(`UPDATE paperboat.user_machines SET configured_capabilities='{}' WHERE id=$1`, host)
	check(false)
	exec(`UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['tunnel_host'],owner_team_id=$2 WHERE id=$1`, host, team)
	check(true)
	if _, _, err = f.repository.ResolveManagementAccount(ctx, owner, tunnel); !errors.Is(err, ErrNotFound) {
		t.Fatalf("team ownership left issuer access: %v", err)
	}
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1`, team)
	check(false)
	exec(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.tunnels SET access_mode='public' WHERE id=$1`, tunnel)
	check(false)
}

func TestSharedTunnelManagementKeepsActorAndDeniesPublication(t *testing.T) {
	repo := &fakeTunnelRepository{managementOwner: "owner_other", managementShared: true}
	service := testService(t, repo, sequentialID())
	// Who may change the access is decided in the change's transaction (TestTunnelSaysItsTeamAndWhoMayOpenItOnPostgres), by
	// the mode as it is stored.
	for mode, want := range map[string]error{" Team ": nil, "": ErrInvalidInput, " ": ErrInvalidInput} {
		_, err := service.PatchTunnel(context.Background(), testRequest(false), "tun_1", PatchTunnelRequest{AccessMode: &mode, MutationInput: MutationInput{ExpectedGeneration: 1, IdempotencyKey: "shared-mode", RequestHash: testHash()}})
		if !errors.Is(err, want) || want == nil && *repo.patch.AccessMode != AccessTeam {
			t.Fatalf("%q patch: %v, sent %v", mode, err, repo.patch.AccessMode)
		}
	}
	name := "new-name"
	_, err := service.PatchTunnel(context.Background(), testRequest(false), "tun_1", PatchTunnelRequest{Name: &name, MutationInput: MutationInput{ExpectedGeneration: 1, IdempotencyKey: "shared-patch", RequestHash: testHash()}})
	if err != nil {
		t.Fatal(err)
	}
	if repo.patch.AccountID != "owner_other" || repo.patch.ActorID != "user_1" || repo.patch.AuditActorID != "user_1" {
		t.Fatalf("shared patch identity: %+v", repo.patch)
	}
	resources := &fakeResourceRepository{managementOwner: "owner_other", managementShared: true}
	resourceService := resourceServiceForTest(t, resources)
	if _, err = resourceService.CreateDomain(context.Background(), testRequest(false), "tun_1", DomainCreateRequest{}); !errors.Is(err, ErrMachinePublicationDenied) {
		t.Fatalf("domain publication: %v", err)
	}
	if _, err = resourceService.ListRoutes(context.Background(), testRequest(false), "tun_1", "", 10); err != nil {
		t.Fatal(err)
	}
	if resources.listRoutesAccount != "owner_other" || resources.listRoutesTunnel != "tun_1" {
		t.Fatal("shared routes did not resolve exact resource owner")
	}
	resources.managementErr = ErrNotFound
	if _, err = resourceService.ListRoutes(context.Background(), testRequest(false), "tun_1", "", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked management: %v", err)
	}
}

// TestMachineActorManagesOnlyItsOwnTunnels: a host actor (machine proof, e.g. a recipe machine) may patch, pause,
// resume and delete a tunnel only when it created it; another host of the same account gets not found.
func TestMachineActorManagesOnlyItsOwnTunnels(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	owner, host := f.addAccount(t, "tunnel_host_owner")
	tunnel := "tun_host_" + f.suffix
	f.createTunnel(t, owner, host, tunnel, "host-tunnel")
	for _, test := range []struct {
		host string
		want error
	}{{host, nil}, {"mch_other_" + f.suffix, ErrNotFound}, {"", nil}} {
		request := testRequest(false)
		request.Actor.AccountID, request.Actor.ActorID, request.Actor.MachineID, request.Actor.HostID = owner, owner, test.host, test.host
		scoped, _, _, err := scopeTunnelManagement(ctx, f.repository, request, tunnel)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.database.InTx(scoped, authorizeTunnelManagementTx); !errors.Is(err, test.want) {
			t.Fatalf("host %q: got %v, want %v", test.host, err, test.want)
		}
	}
}
