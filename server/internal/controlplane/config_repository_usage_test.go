package controlplane

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The status and repository list say who chose each machine's repository (team > tag_rule > recipe > machine) and how
// many machines use it.
func TestConfigRepositoryUsageAndSource(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	owner, member := "cfgsrc_owner_"+suffix, "cfgsrc_member_"+suffix
	teamID := fmt.Sprintf("cfgsrc-%x", sha256.Sum256([]byte(t.Name())))[:17] // a workspace id is a lowercase slug
	environmentID, machineID, recipeID := "cfgsrc_env_"+suffix, "cfgsrc_machine_"+suffix, "cfgsrc_recipe_"+suffix
	cleanupConfigTeamLifecycleFixture(t, store, []string{owner, member}, []string{teamID}, []string{environmentID}, []string{machineID})
	t.Cleanup(func() { // runs before the fixture cleanup: recipes reference the users
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := store.SQL().ExecContext(ctx, `DELETE FROM paperboat.recipes WHERE id=$1`, recipeID); err != nil {
			t.Error(err)
		}
	})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, member} {
		exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, user, "workos_"+user, user+"@example.test")
	}
	exec(`INSERT INTO paperboat.teams (team_id,owner_account,generation) VALUES ($1,$2,1)`, teamID, owner)
	// Selecting a team workspace needs an active membership row, also for the team's owner.
	exec(`INSERT INTO paperboat.team_members (team_id,account_id,membership_generation,role,active) VALUES ($1,$2,1,'admin',true),($1,$3,1,'member',true)`, teamID, owner, member)
	exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, environmentID, "workspace_"+suffix, member)
	exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root) VALUES ($1,$2,$3,'machine','linux','arm64','/workspace')`, machineID, member, environmentID)

	service := NewConfigAssignmentService(store, nil, "warning")
	statuses := NewConfigStatusService(store, nil, 10)
	teamContext := workspace.WithContext(ctx, workspace.Scope{ID: teamID, TeamID: teamID})
	const url = "https://git.example.test/team/config.git"
	memberRepo, err := service.ConnectRepository(ctx, member, "git", url, "config")
	if err != nil {
		t.Fatal(err)
	}
	listed := func(ctx context.Context, user, id string) ConfigRepositoryItem {
		t.Helper()
		items, _, err := service.RepositoryInventory(ctx, user, "", "", "", 100, 0)
		at := slices.IndexFunc(items, func(item ConfigRepositoryItem) bool { return item.ID == id })
		if err != nil || at < 0 {
			t.Fatalf("repositories=%+v err=%v", items, err)
		}
		return items[at]
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machineID, teamID)
	giveTeamConfigRepository(t, store, teamID, owner, member, "https://git.example.test/team/shared.git", "", machineID)
	applied := applyConfigRule(t, service, member, machineID)

	source := func() string {
		t.Helper()
		full, err := statuses.account(ctx, member, nil)
		if err != nil || len(full.Items) != 1 {
			t.Fatalf("status=%+v err=%v", full, err)
		}
		page, err := statuses.AccountInventory(ctx, member, ConfigStatusInventoryOptions{Limit: 50})
		if err != nil || len(page.Items) != 1 || page.Items[0].Source != full.Items[0].Source {
			t.Fatalf("inventory=%+v err=%v (full source %q)", page.Items, err, full.Items[0].Source)
		}
		return full.Items[0].Source
	}
	if got := source(); got != "team" {
		t.Fatalf("team source=%q", got)
	}
	if item := listed(ctx, member, applied.RepositoryID.String); item.MachineCount != 1 {
		t.Fatalf("member repository machine count=%d", item.MachineCount)
	}
	if err := service.Clear(ctx, member, machineID, applied.Version); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, machineID)
	// Clearing revokes the assignment: the machine is Off (not "needs consent") and back in the personal workspace, on
	// both status paths.
	for _, scope := range []struct {
		ctx  context.Context
		rows int
	}{{teamContext, 0}, {workspace.WithContext(ctx, workspace.Scope{ID: "personal"}), 1}} {
		full, err := statuses.account(scope.ctx, member, nil)
		if err != nil || len(full.Items) != scope.rows {
			t.Fatalf("cleared full status=%+v err=%v want %d rows", full.Items, err, scope.rows)
		}
		page, err := statuses.AccountInventory(scope.ctx, member, ConfigStatusInventoryOptions{Limit: 50})
		if err != nil || len(page.Items) != scope.rows {
			t.Fatalf("cleared inventory=%+v err=%v want %d rows", page.Items, err, scope.rows)
		}
		if scope.rows == 1 && (full.Items[0].State != "disabled" || page.Items[0].State != "disabled") {
			t.Fatalf("cleared machine state full=%q inventory=%q, want disabled", full.Items[0].State, page.Items[0].State)
		}
	}
	current, err := service.Assignment(ctx, member, machineID)
	if err != nil {
		t.Fatal(err)
	}
	current, err = assignConfigTestProjection(service, ctx, member, machineID, memberRepo.ID, ConfigModePullOnly, "warning", current.Version)
	if err != nil {
		t.Fatal(err)
	}
	if got := source(); got != "machine" {
		t.Fatalf("machine-chosen source=%q", got)
	}
	auth := sha256.Sum256([]byte(recipeID))
	exec(`INSERT INTO paperboat.recipes (id,token_id,account_id,name,source,canonical,auth_hash,expires_at)
VALUES ($1,$1,$2,'cfgsrc','','{"config":{"repository":"config"}}',$3,now()+interval '1 day')`, recipeID, member, auth[:])
	exec(`INSERT INTO paperboat.recipe_machines (machine_id,recipe_id) VALUES ($1,$2)`, machineID, recipeID)
	if got := source(); got != "recipe" {
		t.Fatalf("recipe-chosen source=%q", got)
	}
	current, err = service.ConfigureProjection(ctx, member, machineID, memberRepo.ID, "", ConfigModePullOnly, false, "warning", current.Version, nil, nil, testConfigurationRevision, ConfigSourceTagRule)
	if err != nil {
		t.Fatal(err)
	}
	if got := source(); got != "tag_rule" {
		t.Fatalf("rule-chosen source=%q", got)
	}
	if err := service.Clear(ctx, member, machineID, current.Version); err != nil {
		t.Fatal(err)
	}
	if got := source(); got != "" {
		t.Fatalf("unassigned source=%q", got)
	}
	if item := listed(ctx, member, memberRepo.ID); item.MachineCount != 0 {
		t.Fatalf("cleared repository machine count=%d", item.MachineCount)
	}
}
