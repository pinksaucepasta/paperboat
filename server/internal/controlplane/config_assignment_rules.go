package controlplane

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// ConfigMachineRuleView is the workspace policy config_sync rule that picks a machine's
// repository when the owner made no explicit choice. TeamID is empty for the personal policy.
// Repository is the name of the repository the team connected, in a personal policy the owner. RepositoryID is the owner's
// row of it; empty means `pb config sync apply` connects RepositoryURL for the owner (State connect_on_apply), or that
// nobody has that repository connected any more (State not_connected).
type ConfigMachineRuleView struct {
	Matched    bool   `json:"matched"`
	TeamID     string `json:"team_id,omitempty"`
	Target     string `json:"target,omitempty"`
	Repository string `json:"repository,omitempty"`
	// RepositoryURL is the address of one the machine reads with credentials of its own.
	RepositoryURL string `json:"repository_url,omitempty"`
	Branch        string `json:"branch,omitempty"`
	RepositoryID  string `json:"repository_id,omitempty"`
	State         string `json:"state"`
	// AllowOtherRepository false: the server refuses another repository for this machine.
	AllowOtherRepository bool `json:"allow_other_repository"`
	// ReadOnly: the team's GitHub connection reads the repository, and nothing is written to it.
	ReadOnly bool `json:"read_only"`
	// Sync: the team's policy starts config sync by itself (config_team_sync.go).
	Start string `json:"start,omitempty"`
	// named is the ID the policy holds behind the name: the team's repository, or the owner's.
	named string
	// signInDue: the owner's SSO sign-in in TeamID ran out. The rule still counts; the team's repository is not given.
	signInDue bool
	// blocked: another team's rule refuses this one's repository on the machine.
	blocked bool
}

// MachineRule is the config_sync rule for one of the user's machines, as machineRules orders them. Where teams' policies
// start the sync, it is the one that waits for the owner, else the one that runs (config_team_sync.go).
// Prior art: Tailscale policy nodeAttrs (attributes chosen by tag in the policy file).
func (s *ConfigAssignmentService) MachineRule(ctx context.Context, userID, machineID string) (ConfigMachineRuleView, error) {
	if _, err := s.ownedMachineEnvironment(ctx, userID, machineID); err != nil {
		return ConfigMachineRuleView{}, err
	}
	syncs, err := teamSyncsOf(ctx, s.store, machineID)
	if err != nil {
		return ConfigMachineRuleView{}, err
	}
	rule := noConfigRule
	if len(syncs.rules) > 0 {
		rule = syncs.rules[0].rule
	}
	if main := syncs.main(); main.state != teamSyncNone && main.rule.Matched && !main.rule.blocked {
		rule = main.rule
		if waiting := syncs.waiting(); len(waiting) > 0 && main.state != teamSyncWaiting {
			rule = waiting[0].rule
		}
	} // a blocked one runs: the team that refuses it is the first rule
	if rule.signInDue {
		return ConfigMachineRuleView{}, workspace.ErrSSORequired
	}
	return rule, nil
}

var noConfigRule = ConfigMachineRuleView{State: "none", AllowOtherRepository: true}

// ruleForRepository is the rule that picks this repository for the machine, else the first one.
func ruleForRepository(ctx context.Context, store *db.DB, userID, machineID, repositoryID string) (ConfigMachineRuleView, error) {
	rules, err := machineRules(ctx, store, userID, machineID)
	if err != nil || len(rules) == 0 {
		return noConfigRule, err
	}
	for _, rule := range rules {
		if rule.RepositoryID == repositoryID && !rule.blocked {
			return rule, nil
		}
	}
	return rules[0], nil
}

// machineRules are the config_sync rules for a machine already known to be userID's: the owner's personal policy's alone,
// else those of the teams the machine is shared into (by team ID); in each policy the first rule whose target is machine:*
// or one of the machine's tags. A team rule that refuses other repositories comes before the owner's and blocks the other
// teams'. A machine a team owns follows that team's policy only, whoever added it. The team's policy counts as in
// team_machine_bound_for except for the SSO sign-in: letting it run out must not free the machine from the rule.
func machineRules(ctx context.Context, store *db.DB, userID, machineID string) ([]ConfigMachineRuleView, error) {
	rows, err := store.SQL().QueryContext(ctx, `
SELECT coalesce(p.team_id,''), p.source,
       coalesce((SELECT string_agg(t.tag,' ') FROM workspace_policy_tags t WHERE t.policy_id=p.id AND t.machine_id=$2),''),
       p.team_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.owner_team_id=p.team_id) AND NOT team_member_sso_ok(p.team_id,$1)
FROM workspace_policies p
WHERE p.owner_account=$1 AND NOT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.owner_team_id IS NOT NULL)
   OR p.team_id=(SELECT m.owner_team_id FROM live_user_machines m WHERE m.id=$2 AND config_sync_bound($1,m.owner_team_id,m.id))
   OR p.team_id=ANY(ARRAY(SELECT b.team_id FROM team_resource_bindings b JOIN teams t USING (team_id) JOIN team_members member USING (team_id) JOIN user_machines m ON m.id=b.resource_id
       WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active AND t.deleted_at IS NULL AND member.account_id=$1 AND member.active
         AND m.revoked_at IS NULL AND m.deleted_at IS NULL
         AND m.owner_team_id IS NULL AND b.owner_account=m.user_id AND team_paid_entitled(t.team_id)))
ORDER BY p.team_id IS NOT NULL, p.team_id`, userID, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []ConfigMachineRuleView
	refusing := -1
	for rows.Next() {
		var teamID, source, tags string
		var signInDue bool
		if err := rows.Scan(&teamID, &source, &tags, &signInDue); err != nil {
			return nil, err
		}
		d, errs := policy.Parse([]byte(source))
		if len(errs) > 0 {
			continue // stored policies passed validation; an unparsable one picks nothing
		}
		rule, target, ok := d.ConfigSyncFor(strings.Fields(tags))
		if !ok {
			continue
		}
		allowOther := rule.AllowOtherRepository == nil || *rule.AllowOtherRepository
		if !allowOther && refusing < 0 {
			refusing = len(rules)
		}
		branch := rule.Branch
		if branch == "" && teamID != "" {
			branch = "main"
		}
		named, name := policy.RepositoryRef(rule.Repository)
		rules = append(rules, ConfigMachineRuleView{Matched: true, TeamID: teamID, Target: target, Repository: name, named: named, Branch: branch, State: "not_connected",
			AllowOtherRepository: allowOther, Start: rule.Start, signInDue: signInDue})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	switch personal := len(rules) > 0 && rules[0].TeamID == ""; {
	case personal && refusing < 0:
		rules = rules[:1]
	case personal:
		rules = rules[refusing : refusing+1]
	case refusing >= 0:
		first := rules[refusing]
		rules = append([]ConfigMachineRuleView{first}, slices.Delete(rules, refusing, refusing+1)...)
		for i := range rules[1:] {
			rules[i+1].blocked = true
		}
	}
	for i := range rules {
		if err := connectRule(ctx, store, userID, &rules[i]); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

// connectRule finds the repository a rule means by the ID the policy holds. Another one with the same name never counts.
func connectRule(ctx context.Context, store *db.DB, userID string, view *ConfigMachineRuleView) (err error) {
	if view.TeamID == "" {
		return connectPersonalRule(ctx, store, userID, view)
	}
	if view.named != "" {
		if err = teamRepositoryForRule(ctx, store, userID, view); err != nil {
			return err
		}
		if view.ReadOnly && view.signInDue {
			view.RepositoryID = ""
			return nil
		}
	}
	if view.RepositoryURL != "" {
		view.State = "connect_on_apply"
		err = store.SQL().QueryRowContext(ctx, `SELECT id FROM control_config_repositories
WHERE owner_user_id=$1 AND state='active' AND credential_capability IS DISTINCT FROM $4 AND (external_ref=$2 OR clone_url=$2) AND default_branch=$3
ORDER BY created_at, id LIMIT 1`, userID, view.RepositoryURL, view.Branch, teamRepositoryCapability).Scan(&view.RepositoryID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if view.RepositoryID != "" {
		view.State = "connected"
	}
	return nil
}

// connectPersonalRule finds the owner's repository a rule of their own policy means. It is connected with one branch: a rule
// that names none means that one, and a rule that names another finds nothing.
func connectPersonalRule(ctx context.Context, store *db.DB, userID string, view *ConfigMachineRuleView) error {
	var name, branch string
	err := store.SQL().QueryRowContext(ctx, `SELECT display_name,coalesce(default_branch,'main') FROM control_config_repositories
WHERE id=$1 AND owner_user_id=$2 AND state='active' AND credential_capability IS DISTINCT FROM $3`, view.named, userID, teamRepositoryCapability).Scan(&name, &branch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		view.Repository, view.Branch = name, cmp.Or(view.Branch, branch)
		if view.Branch == branch {
			view.RepositoryID, view.State = view.named, "connected"
		}
	}
	view.Branch = cmp.Or(view.Branch, "main")
	return nil
}
