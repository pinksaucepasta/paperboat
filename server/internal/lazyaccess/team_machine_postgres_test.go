package lazyaccess

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// On a team's machine the browser ports are the team's: whoever may manage tunnels there makes, changes and removes them, and
// they open after the person who added the machine has left.
func TestPoliciesOfATeamsMachinePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err = db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	boss, enroller, member, other, stranger := "boss_"+suffix, "enroller_"+suffix, "member_"+suffix, "other_"+suffix, "stranger_"+suffix
	team, elsewhere, machine, environment := "lap-"+suffix, "lap-else-"+suffix, "mach_lapteam_"+suffix, "env_lapteam_"+suffix
	for _, account := range []string{boss, enroller, member, other, stranger} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.lazy_activations WHERE policy_id IN (SELECT id FROM paperboat.lazy_access_policies WHERE machine_id=$1)`, machine)
		exec(`DELETE FROM paperboat.lazy_access_policies WHERE machine_id=$1`, machine)
		exec(`DELETE FROM paperboat.tunnels WHERE created_by_host_id=$1`, machine)
		exec(`DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`, machine)
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, machine)
		exec(`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		exec(`DELETE FROM paperboat.teams WHERE team_id IN ($1,$2)`, team, elsewhere)
		exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
	})
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$3,1),($2,$4,1)`, team, elsewhere, boss, stranger)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($1,$4,1,'member',true),($1,$5,1,'member',true),($1,$6,1,'member',true),($2,$7,1,'admin',true)`,
		team, elsewhere, boss, enroller, member, other, stranger)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',5,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,configured_capabilities,owner_team_id)
 VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1,ARRAY['tunnel_host'],$4)`, machine, enroller, environment, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, machine, enroller)
	teamstest.SetMachineAccess(t, database, team, machine, member, "tunnel_manage")

	policies, err := NewService(database, "tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	input := func(port int) UpsertRequest {
		return UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", port)}, AccessMode: "private", ExpiresAt: time.Now().Add(time.Hour)}
	}
	p, err := policies.Upsert(ctx, member, input(3400))
	if err != nil {
		t.Fatalf("a member with the grant: %v", err)
	}
	for who, account := range map[string]string{"the enroller": enroller, "a member without the grant": other, "another team's owner": stranger} {
		if _, err := policies.Upsert(ctx, account, input(3401)); !errors.Is(err, ErrDenied) {
			t.Errorf("%s adds a port: %v", who, err)
		}
		if _, err := policies.Get(ctx, account, p.ID); !errors.Is(err, ErrDenied) {
			t.Errorf("%s reads one: %v", who, err)
		}
		if listed, err := policies.List(ctx, account); err != nil || len(listed) != 0 {
			t.Errorf("%s lists %+v, %v", who, listed, err)
		}
		if err := policies.Delete(ctx, account, p.ID, p.Generation); !errors.Is(err, ErrDenied) {
			t.Errorf("%s removes one: %v", who, err)
		}
	}
	var owners, makers int
	if err := database.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='lazy_policy' AND resource_id=$2 AND active),
 (SELECT count(*) FROM paperboat.team_resource_grants WHERE team_id=$1 AND resource_id=$2 AND account_id=$3 AND active)`, team, p.ID, member).Scan(&owners, &makers); err != nil || owners != 1 || makers != 2 {
		t.Errorf("the port is the team's %d times, its maker has %d rights, %v", owners, makers, err)
	}

	if err := database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		return teams.RemoveMemberTx(ctx, tx, team, enroller)
	}); err != nil {
		t.Fatal(err)
	}
	change := input(3400)
	change.ID, change.ExpectedGeneration, change.AccessMode = p.ID, p.Generation, "team"
	if p, err = policies.Upsert(ctx, member, change); err != nil || p.AccessMode != "team" {
		t.Fatalf("changed after the enroller left: %+v, %v", p, err)
	}
	// The ID of a port on another machine that the same person added is one that does not exist here.
	second := machine + "_second"
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,configured_capabilities,owner_team_id)
 VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1,ARRAY['tunnel_host'],$3)`, second, enroller, team)
	defer exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, second)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, second, enroller)
	teamstest.SetMachineAccess(t, database, team, second, member, "tunnel_manage")
	elsewhereChange := change
	elsewhereChange.MachineID, elsewhereChange.ExpectedGeneration = second, p.Generation
	if _, err := policies.Upsert(ctx, member, elsewhereChange); !errors.Is(err, ErrDenied) {
		t.Errorf("changed through another machine: %v", err)
	}
	if listed, err := policies.List(ctx, member); err != nil || len(listed) != 1 || listed[0].ID != p.ID {
		t.Errorf("listed after the enroller left: %+v, %v", listed, err)
	}

	// Somebody opens it: the tunnel this starts is the team's, made by its machine.
	store, err := tunnelstore.New(database)
	if err != nil {
		t.Fatal(err)
	}
	repository, err := tunnelv1.NewRepository(database)
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureLeaseDomains(repository)
	leases, err := tunnellease.NewService(store, tunnellease.Config{EndpointDomain: "tunnel.example.test", Tunnels: repository})
	if err != nil {
		t.Fatal(err)
	}
	builder, err := tunnelv1.NewEndpointBuilder("https://tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	service, err := tunnelv1.NewService(repository, tunnelv1.Config{EndpointBuilder: builder, CursorKey: make([]byte, 32)})
	if err != nil {
		t.Fatal(err)
	}
	tunnels := startedTunnels{Service: service, entered: make(chan string, 1)}
	activator := &Activator{DB: database, OwnerLease: 5 * time.Minute, Leases: leases, Tunnels: tunnels}
	if err := activator.RecordLazyRuntimeObservation(ctx, environment, machine, RuntimeObservation{Schema: "paperboat.lazy-runtime/v1", BootID: "boot_lazy_team_" + suffix, InstallationGeneration: 1, StartedAt: time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)}); err != nil {
		t.Fatal(err)
	}
	requestCtx, leave := context.WithCancel(ctx)
	defer leave()
	returned := make(chan error, 1)
	go func() {
		_, err := activator.Activate(requestCtx, ActivationRequest{PolicyID: p.ID, OwnerAccountID: p.AccountID, PolicyGeneration: p.Generation, AuthorityDeadline: time.Now().Add(5 * time.Minute), Check: func(context.Context) error { return nil }})
		returned <- err
	}()
	var started string
	select {
	case started = <-tunnels.entered:
	case err := <-returned:
		t.Fatalf("it did not open: %v", err)
	}
	var ownerTeam, maker string
	var stands bool
	if err := database.SQL().QueryRowContext(ctx, `SELECT coalesce(owner_team_id,''),created_by_actor_id,paperboat.workspace_tunnel_stands(account_id,owner_team_id,id) FROM paperboat.tunnels WHERE id=$1`, started).Scan(&ownerTeam, &maker, &stands); err != nil || ownerTeam != team || maker != machine || !stands {
		t.Errorf("started for team %q by %q, goes on %v, %v", ownerTeam, maker, stands, err)
	}
	leave()
	<-returned
	for { // whoever waited is gone, so it stops again
		var active bool
		if err := database.SQL().QueryRowContext(ctx, `SELECT end_reason IS NULL FROM paperboat.tunnel_leases WHERE tunnel_id=$1`, started).Scan(&active); err != nil {
			t.Fatal(err)
		}
		if !active {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := policies.Delete(ctx, member, p.ID, p.Generation); err != nil {
		t.Errorf("a member removes it: %v", err)
	}

	// Whoever made a tunnel or port there opens it while they may still make one there; the team's tunnel goes on without them.
	teamstest.SetMachineAccess(t, database, team, machine, other, "tunnel_manage")
	exec(`UPDATE paperboat.user_machines SET public_identity_key=repeat('k',43) WHERE id=$1`, machine) // an installed machine: it takes a tunnel
	port, err := policies.Upsert(ctx, member, input(3500))
	if err != nil {
		t.Fatal(err)
	}
	made, err := service.CreateTunnel(workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team}), tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: enroller, ActorID: member, MachineID: machine, HostID: machine, HostTeamID: team, Role: "user", Scopes: []string{"tunnels:write"}}},
		tunnelv1.CreateTunnelRequest{Name: "makers-own", AccessMode: "private", Origin: tunnelv1.OriginRequest{Scheme: "http", Address: "127.0.0.1:3600"}, MutationInput: tunnelv1.MutationInput{IdempotencyKey: "makers-" + suffix, RequestHash: sha256.Sum256([]byte(suffix))}})
	if err != nil {
		t.Fatal(err)
	}
	opens := func(what, kind, id string, want bool) {
		t.Helper()
		if _, err := teams.NewService(database).Authorize(ctx, member, team, kind, id, "use"); (err == nil) != want || err != nil && !errors.Is(err, teams.ErrForbidden) {
			t.Errorf("%s: the maker opens the %s = %v, want %v", what, kind, err, want)
		}
	}
	reaches := func(what string, want bool) {
		t.Helper()
		tx, err := database.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := machineservices.ResolveTx(ctx, tx, member, machine, 3500); (err == nil) != want || err != nil && !errors.Is(err, machineservices.ErrDenied) {
			t.Errorf("%s: the maker reaches the port with pb = %v, want %v", what, err, want)
		}
	}
	opens("with the right", "lazy_policy", port.ID, true)
	opens("with the right", "tunnel", made.Tunnel.ID, true)
	reaches("with the right", true)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$1,$1,'pb','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, member)
	session := "makers_session_" + suffix
	exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,capabilities,team_id,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence)
 SELECT 'control_plane_signed',$1,$2,$3,$4,$3,'',now()+interval '1 hour','{private_access}',a.team_id,3500,a.source_kind,a.source_id,a.source_generation,paperboat.machine_service_team_fence($3,$2,a.source_kind,a.source_id,a.team_id)
 FROM paperboat.machine_service_authorities($3,$2,3500) a`, session, machine, member, environment)
	allowed := func() (yes bool) {
		t.Helper()
		if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.machine_service_session_allowed($1)`, session).Scan(&yes); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if !allowed() {
		t.Error("the maker's open connection is refused with the right")
	}
	teamstest.SetMachineAccess(t, database, team, machine, member)
	var state string
	if err := database.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.user_machine_access_sessions WHERE id=$1`, session).Scan(&state); err != nil || state != "revoked" || allowed() {
		t.Errorf("the maker's open connection without the right is %s, %v", state, err)
	}
	opens("without the right", "lazy_policy", port.ID, false)
	opens("without the right", "tunnel", made.Tunnel.ID, false)
	reaches("without the right", false)
	if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.workspace_tunnel_stands(account_id,owner_team_id,id) FROM paperboat.tunnels WHERE id=$1`, made.Tunnel.ID).Scan(&stands); err != nil || !stands {
		t.Errorf("the tunnel goes on for the others = %v, %v", stands, err)
	}
	// What an admin gives them stays, whatever the policy says about making tunnels.
	for kind, id := range map[string]string{"lazy_policy": port.ID, "tunnel": made.Tunnel.ID} {
		current, err := teams.NewService(database).Get(ctx, boss, team)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := teams.NewService(database).Grant(ctx, boss, team, teams.GrantRequest{OperationID: "give_" + kind, ExpectedGeneration: current.Generation, AccountID: member, ResourceKind: kind, ResourceID: id, Permission: "use", Active: true}); err != nil {
			t.Fatal(err)
		}
		opens("given by an admin", kind, id, true)
	}
	reaches("given by an admin", true)
}
