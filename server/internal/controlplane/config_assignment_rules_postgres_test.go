package controlplane

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A machine's config repository rule comes from the owner's personal policy first, then its
// team policies, except that a team rule refusing other repositories comes before both; the first rule matching machine:* or one of its tags wins, and the ID
// behind its name resolves to the owner's entry of that repository with that branch.
func TestConfigMachineRulePersonalBeforeTeamAndOwnerRepository(t *testing.T) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	user, env, machine, team := "cfgrule_user_"+suffix, "cfgrule_env_"+suffix, "cfgrule_machine_"+suffix, "cfgrule-"+strconv.FormatInt(time.Now().UnixNano(), 36)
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
	personalRule := func(id string) string {
		return `{"config_sync":[{"dst":["machine:*"],"repository":"#` + id + ` dotfiles"}]}`
	}
	personal := policy("owner_account", user, personalRule("gone"))
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || !rule.Matched || rule.TeamID != "" || rule.Target != "machine:*" || rule.Branch != "main" || rule.State != "not_connected" || rule.RepositoryID != "" {
		t.Fatalf("personal rule, repository not connected: %+v %v", rule, err)
	}

	dotfiles, err := service.ConnectRepository(ctx, user, "git", "https://git.example.test/me/dotfiles.git", "dotfiles")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE id=$1`, personal, personalRule(dotfiles.ID))
	if rule, err = service.MachineRule(ctx, user, machine); err != nil || rule.State != "connected" || rule.RepositoryID != dotfiles.ID || rule.Repository != "dotfiles" {
		t.Fatalf("personal rule: %+v %v", rule, err)
	}

	// The rule means the branch the repository is connected with; another one is not connected.
	master, err := service.ConnectRepository(ctx, user, "git", "https://git.example.test/me/old.git", "old", "master")
	if err != nil {
		t.Fatal(err)
	}
	for branch, want := range map[string]string{"": "connected", `,"branch":"master"`: "connected", `,"branch":"live"`: "not_connected"} {
		exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE id=$1`, personal, `{"config_sync":[{"dst":["machine:*"],"repository":"#`+master.ID+` old"`+branch+`}]}`)
		if rule, err = service.MachineRule(ctx, user, machine); err != nil || rule.State != want || (rule.RepositoryID == master.ID) != (want == "connected") || want == "connected" && rule.Branch != "master" {
			t.Fatalf("personal rule with %q: %+v %v", branch, rule, err)
		}
	}
	exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE id=$1`, personal, personalRule(dotfiles.ID))

	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, user)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, user)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, team)
	repository := func(address, name string) string {
		t.Helper()
		if err := service.ConnectTeamRepositoryAddress(ctx, user, team, address, name, ""); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := store.SQL().QueryRowContext(ctx, `SELECT external_repository_id FROM paperboat.team_config_repositories WHERE team_id=$1 AND clone_url=$2`, team, address).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return "#" + id + " " + name
	}
	ci, prod := repository("https://git.example.test/acme/ci.git", "ci"), repository("https://git.example.test/acme/prod.git", "prod")
	teamRules := `{"tags":{"tag:prod":["machine:#` + machine + `"]},"config_sync":[
		{"dst":["tag:ci"],"repository":"` + ci + `"},
		{"dst":["tag:prod"],"repository":"` + prod + `","branch":"live"}]}`
	teamPolicy := policy("team_id", team, teamRules)
	exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) VALUES($1,'tag:prod',$2)`, teamPolicy, machine)
	rule, _ = service.MachineRule(ctx, user, machine)
	if rule.TeamID != "" {
		t.Fatalf("a team the machine is not shared into decided: %+v", rule)
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, machine, user)
	connected, err := service.ConnectRepository(ctx, user, "git", "https://git.example.test/acme/prod.git", "Prod", "live")
	if err != nil {
		t.Fatal(err)
	}
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.TeamID != "" || rule.Repository != "dotfiles" {
		t.Fatalf("a team the machine is shared into came before its owner's own rule: %+v %v", rule, err)
	}
	teamSource := `{"config_sync":[{"dst":["machine:*"],"repository":"` + prod + `","allow_other_repository":false}]}`
	exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE id=$1`, teamPolicy, teamSource)
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.TeamID != team || rule.AllowOtherRepository {
		t.Fatalf("a team rule that refuses other repositories: %+v %v", rule, err)
	}
	exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE id=$1`, teamPolicy, teamRules)
	exec(`UPDATE paperboat.workspace_policies SET source='{}' WHERE id=$1`, personal)
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.TeamID != team || rule.Target != "tag:prod" || rule.Repository != "prod" || rule.Branch != "live" || rule.State != "connected" || rule.RepositoryID != connected.ID {
		t.Fatalf("team tag rule: %+v %v", rule, err)
	}

	if !rule.AllowOtherRepository || rule.ReadOnly {
		t.Fatalf("owner's repository under a team rule: %+v", rule)
	}
	// One the team's GitHub connection reads is the team's, never the owner's own entry of the same address.
	exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by) VALUES($1,'41',7,'acme/prod','https://git.example.test/acme/prod.git','main',$2)`, team, user)
	exec(`UPDATE paperboat.workspace_policies SET source=replace(source,$2,'#41 acme/prod') WHERE id=$1`, teamPolicy, prod)
	rule, err = service.MachineRule(ctx, user, machine)
	if err != nil || rule.RepositoryID == "" || rule.RepositoryID == connected.ID || !rule.ReadOnly || rule.State != "connected" || rule.Branch != "live" {
		t.Fatalf("team repository: %+v %v", rule, err)
	}
	if again, err := service.MachineRule(ctx, user, machine); err != nil || again.RepositoryID != rule.RepositoryID {
		t.Fatalf("a second read made another row: %+v %v", again, err)
	}
}

// A repository a team connects by its address is given by the policy like any other, read with the machine's own
// credentials, and stays the same one by its ID: under a new name it goes on, and another address, a member's own
// repository or a later one with its name never takes its place.
func TestTeamRepositoryByAddress(t *testing.T) {
	f := newTeamSyncFixture(t)
	ctx := context.Background()
	f.policy(teamSyncURL, "") // the plan and the machines in the team
	const address = "ssh://git@git.example.test/ops/on-site.git"
	connect := func(user, address, name string) error {
		return f.service.ConnectTeamRepositoryAddress(ctx, user, f.team, address, name, "")
	}
	if err := connect(f.member, address, "on-site"); !errors.Is(err, ErrAssignmentForbidden) {
		t.Fatalf("a member connected a repository: %v", err)
	}
	for _, refused := range []string{"https://me:secret@git.example.test/a.git", "me:secret@git.example.test:a.git", "https://secret@git.example.test/a.git", "ssh://git:secret@git.example.test/a.git", "relative/path", ""} {
		if err := connect(f.owner, refused, "a"); !errors.Is(err, ErrAssignmentInvalid) {
			t.Errorf("%q: %v", refused, err)
		}
	}
	for _, name := range []string{"#4242", "two\nlines"} {
		if err := connect(f.owner, address, name); !errors.Is(err, ErrAssignmentInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if err := connect(f.owner, address, "on-site"); err != nil {
		t.Fatal(err)
	}
	if err := connect(f.owner, "/srv/other.git", "ON-SITE"); !errors.Is(err, ErrRepositoryNameTaken) {
		t.Fatalf("the name of another repository: %v", err)
	}
	if err := connect(f.owner, "/srv/on-site.git", ""); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	list := func() map[string]TeamConfigRepository {
		t.Helper()
		items, err := f.service.TeamRepositories(ctx, f.owner, f.team)
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]TeamConfigRepository{}
		for _, item := range items {
			byName[item.DisplayName], ids[item.DisplayName] = item, item.RepositoryID
		}
		return byName
	}
	if got := list(); got["on-site"].Provider != "git" || got["on-site"].URL != address || got["on-site-2"].URL != "/srv/on-site.git" || got["acme/config"].Provider != "github" {
		t.Fatalf("listed %+v", got)
	}
	// A GitHub repository has the name it has there, so it gets a number where another has that name.
	if err := connect(f.owner, "/srv/site.git", "acme/site"); err != nil {
		t.Fatal(err)
	}
	f.service.SetTeamRepositoryCheck(func(context.Context, string, string, string) (TeamRepositoryGrant, error) {
		return TeamRepositoryGrant{InstallationID: 7, RepositoryID: "99", DisplayName: "acme/site", CloneURL: "https://git.example.test/acme/site.git", Branch: "main"}, nil
	})
	if err := f.service.ConnectTeamRepository(ctx, f.owner, f.team, "99", ""); err != nil {
		t.Fatal(err)
	}
	if got := list(); got["acme/site"].URL != "/srv/site.git" || got["acme/site-2"].RepositoryID != "99" {
		t.Fatalf("a GitHub repository with the name of another: %+v", got)
	}
	f.exec(`UPDATE paperboat.workspace_policies SET source=$2 WHERE team_id=$1`, f.team, `{"config_sync":[{"dst":["machine:*"],"repository":"#`+ids["on-site"]+` on-site","allow_other_repository":false}]}`)
	expect := func(when, state, name, url string) ConfigMachineRuleView {
		t.Helper()
		rule, err := f.service.MachineRule(ctx, f.member, f.shared)
		if err != nil || rule.State != state || rule.Repository != name || rule.RepositoryURL != url || rule.ReadOnly || rule.AllowOtherRepository {
			t.Fatalf("%s: %+v %v", when, rule, err)
		}
		return rule
	}
	expect("not connected by the member yet", "connect_on_apply", "on-site", address)
	own := func(address, name string) string {
		t.Helper()
		item, err := f.service.ConnectRepository(ctx, f.member, "git", address, name)
		if err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	assign := func(repository string) error {
		_, err := assignConfigTestProjection(f.service, ctx, f.member, f.shared, repository, ConfigModePullOnly, "", 0)
		return err
	}
	namesake := own("https://git.example.test/me/on-site.git", "on-site")
	if err := assign(namesake); !errors.Is(err, ErrAssignmentRepositoryRefused) {
		t.Fatalf("the member's own repository of that name: %v", err)
	}
	expect("beside the member's own of that name", "connect_on_apply", "on-site", address)
	mine := own(address, "from-work")
	if rule := expect("connected by the member", "connected", "on-site", address); rule.RepositoryID != mine {
		t.Fatalf("the rule chose %q, not %q", rule.RepositoryID, mine)
	}
	if err := connect(f.admin, address, "servers"); err != nil {
		t.Fatal(err)
	}
	if rule := expect("renamed", "connected", "servers", address); rule.RepositoryID != mine {
		t.Fatalf("renamed: %+v", rule)
	}
	if err := connect(f.owner, "ssh://git@git.example.test/ops/moved.git", "moved"); err != nil {
		t.Fatal(err)
	}
	if list(); ids["moved"] == ids["servers"] || ids["servers"] != ids["on-site"] {
		t.Fatalf("IDs %v", ids)
	}
	if err := assign(mine); err != nil {
		t.Fatalf("the team's repository: %v", err)
	}
	if err := f.service.DisconnectTeamRepository(ctx, f.owner, f.team, ids["servers"]); err != nil {
		t.Fatal(err)
	}
	if err := connect(f.owner, "/srv/new.git", "servers"); err != nil {
		t.Fatal(err)
	}
	if rule := expect("removed, and its name given to another", "not_connected", "on-site", ""); rule.RepositoryID != "" {
		t.Fatalf("removed: %+v", rule)
	}
	for _, repository := range []string{namesake, mine, own("/srv/new.git", "new")} {
		if _, err := assignConfigTestProjection(f.service, ctx, f.member, f.shared, repository, ConfigModePullOnly, "", 1); !errors.Is(err, ErrAssignmentRepositoryRefused) {
			t.Errorf("another repository after the rule's was removed: %v", err)
		}
	}
}

// A person's own repositories have different names too, as files name them.
func TestPersonalRepositoryNamesAreUnique(t *testing.T) {
	f := newTeamSyncFixture(t)
	connect := func(address, name string) (string, error) {
		item, err := f.service.ConnectRepository(context.Background(), f.member, "git", address, name)
		return item.DisplayName, err
	}
	for _, step := range []struct {
		address, name, want string
		err                 error
	}{
		{"/srv/dotfiles.git", "", "dotfiles", nil},
		{"https://git.example.test/me/dotfiles.git", "", "dotfiles-2", nil},
		{"https://git.example.test/me/dotfiles.git", "Dotfiles", "", ErrRepositoryNameTaken},
		{"https://git.example.test/me/dotfiles.git", "laptop", "laptop", nil},
		{"https://git.example.test/me/dotfiles.git", "", "laptop", nil},
	} {
		if got, err := connect(step.address, step.name); !errors.Is(err, step.err) || got != step.want {
			t.Errorf("%s as %q: %q %v", step.address, step.name, got, err)
		}
	}
}
