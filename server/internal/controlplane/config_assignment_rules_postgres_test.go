package controlplane

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"
)

// A machine's config repository rule comes only from the policy of the workspace that owns it:
// the owner's personal policy for a personal machine (even when shared into teams), and the
// owning team's policy for a team-owned machine; the first rule matching machine:* or one of its
// tags wins.
func TestConfigMachineRuleOwnerWorkspaceOnly(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	user, env, machine := "cfgrule_user_"+suffix, "cfgrule_env_"+suffix, "cfgrule_machine_"+suffix
	team := "cfgrule-team-" + strings.ToLower(suffix)
	teamB := "cfgrule-teamb-" + strings.ToLower(suffix)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, user, "workos_"+user, user+"@example.test")
	exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, env, "workspace_"+suffix, user)
	key := enrollmentTestPrivateKey(env).Public().(ed25519.PublicKey)
	exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,public_identity_key,seat_state) VALUES ($1,$2,$3,'machine','linux','arm64','/workspace',$4,'occupied')`, machine, user, env, base64.RawURLEncoding.EncodeToString(key))
	service := NewConfigAssignmentService(store, nil, "warning-1")

	rule, err := service.MachineRule(ctx, user, machine)
	if err != nil || rule.Matched || rule.State != "none" {
		t.Fatalf("no policy: %+v %v", rule, err)
	}
	if _, err := service.MachineRule(ctx, "someone-else", machine); err != ErrAssignmentForbidden {
		t.Fatalf("another account read the rule: %v", err)
	}

	policy := func(column, key, source string) int64 {
		t.Helper()
		var id int64
		if err := store.SQL().QueryRowContext(ctx, `INSERT INTO paperboat.workspace_policies(`+column+`,version,source,digest) VALUES($1,1,$2,'sha256:x') RETURNING id`, key, source).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	policy("owner_account", user, `{"config_sync":[{"dst":["machine:*"],"repository":"https://git.example.test/me/dotfiles.git"}]}`)
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || !rule.Matched || rule.TeamID != "" || rule.Target != "machine:*" || rule.Branch != "main" || rule.State != "connect_on_apply" || rule.RepositoryID != "" {
		t.Fatalf("personal rule, repository not connected: %+v %v", rule, err)
	}

	for _, tm := range []string{team, teamB} {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, tm, user)
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, tm, user)
		exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, tm)
	}
	teamPolicy := policy("team_id", team, `{"tags":{"tag:prod":["machine:#`+machine+`"]},"config_sync":[
		{"dst":["tag:ci"],"repository":"https://git.example.test/acme/ci.git"},
		{"dst":["tag:prod"],"repository":"https://git.example.test/acme/prod.git","branch":"live"}]}`)
	exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) VALUES($1,'tag:prod',$2)`, teamPolicy, machine)
	policy("team_id", teamB, `{"config_sync":[{"dst":["machine:*"],"repository":"https://git.example.test/other/cfg.git"}]}`)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$3,$4),($2,'machine',$3,$4)`, team, teamB, machine, user)
	// A Personal machine shared into two teams still uses only the Personal rule.
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || !rule.Matched || rule.TeamID != "" || rule.Repository != "https://git.example.test/me/dotfiles.git" {
		t.Fatalf("shared personal machine followed a team rule: %+v %v", rule, err)
	}
	// Once owned by team, only team's rule applies (not Personal and not teamB).
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine, team)
	connected, err := service.ConnectRepository(ctx, user, "git", "https://git.example.test/acme/prod.git", "Prod", "live")
	if err != nil {
		t.Fatal(err)
	}
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.TeamID != team || rule.Target != "tag:prod" || rule.Repository != "https://git.example.test/acme/prod.git" || rule.Branch != "live" || rule.State != "connected" || rule.RepositoryID != connected.ID {
		t.Fatalf("team-owned machine rule: %+v %v", rule, err)
	}

	// The team's own connection to that address comes before the owner's repository, whatever form the policy writes.
	if !rule.AllowOtherRepository || rule.ReadOnly {
		t.Fatalf("owner's repository under a team rule: %+v", rule)
	}
	exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by) VALUES($1,'41',7,'acme/prod','https://git.example.test/Acme/prod.git','main',$2)`, team, user)
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.RepositoryID == "" || rule.RepositoryID == connected.ID || !rule.ReadOnly || rule.State != "connected" || rule.Branch != "live" {
		t.Fatalf("team repository: %+v %v", rule, err)
	}
	if again, err := service.MachineRule(ctx, user, machine); err != nil || again.RepositoryID != rule.RepositoryID {
		t.Fatalf("a second read made another row: %+v %v", again, err)
	}
}

func TestRepositoryAddressNamesTheSameRepository(t *testing.T) {
	for _, form := range []string{"https://git.example.test/Acme/Prod.git", "https://git.example.test/acme/prod/", "git@git.example.test:acme/prod.git", "ssh://git@git.example.test/acme/prod"} {
		if got := repositoryAddress(form); got != "git.example.test/acme/prod" {
			t.Errorf("%s: %s", form, got)
		}
	}
	for _, other := range []string{"https://git.example.test/acme/prod2.git", "https://evil.example.test/git.example.test/acme/prod", "https://evil.example.test/x@git.example.test/acme/prod"} {
		if repositoryAddress(other) == "git.example.test/acme/prod" {
			t.Errorf("%s passes for the repository", other)
		}
	}
}
