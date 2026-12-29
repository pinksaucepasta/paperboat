package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// ConfigMachineRuleView is the workspace policy config_sync rule that picks a machine's
// repository when the owner made no explicit choice. TeamID is empty for the personal policy.
// RepositoryID is the repository the team connected at that address, else the owner's connected repository with that
// URL and branch; empty means `pb config sync apply` connects it for the owner (State connect_on_apply).
type ConfigMachineRuleView struct {
	Matched      bool   `json:"matched"`
	TeamID       string `json:"team_id,omitempty"`
	Target       string `json:"target,omitempty"`
	Repository   string `json:"repository,omitempty"`
	Branch       string `json:"branch,omitempty"`
	RepositoryID string `json:"repository_id,omitempty"`
	State        string `json:"state"`
	// AllowOtherRepository false: the server refuses another repository for this machine.
	AllowOtherRepository bool `json:"allow_other_repository"`
	// ReadOnly: the team's GitHub connection reads the repository, and nothing is written to it.
	ReadOnly bool `json:"read_only"`
	// Sync: the team's policy starts config sync by itself (config_team_sync.go).
	Sync string `json:"sync,omitempty"`
	// signInDue: the owner's SSO sign-in in TeamID ran out. The rule still counts; the team's repository is not given.
	signInDue bool
}

// MachineRule resolves the config_sync rule for one of the user's machines: the owner's personal policy, then the
// policies of the teams the machine is shared into (by team ID); the first rule whose target is machine:* or one of the
// machine's tags in that policy wins. Only a team rule that refuses other repositories comes before the owner's.
// Prior art: Tailscale policy nodeAttrs (attributes chosen by tag in the policy file).
func (s *ConfigAssignmentService) MachineRule(ctx context.Context, userID, machineID string) (ConfigMachineRuleView, error) {
	if _, err := s.ownedMachineEnvironment(ctx, userID, machineID); err != nil {
		return ConfigMachineRuleView{}, err
	}
	rule, err := machineRule(ctx, s.store, userID, machineID)
	if err == nil && rule.signInDue {
		return ConfigMachineRuleView{}, workspace.ErrSSORequired
	}
	return rule, err
}

// machineRule is MachineRule for a machine already known to be userID's. A machine a team owns follows that team's policy
// only, whoever added it. The team's policy counts as in
// team_machine_bound_for except for the SSO sign-in: letting it run out must not free the machine from the rule.
func machineRule(ctx context.Context, store *db.DB, userID, machineID string) (ConfigMachineRuleView, error) {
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
		return ConfigMachineRuleView{}, err
	}
	defer rows.Close()
	view := ConfigMachineRuleView{State: "none", AllowOtherRepository: true}
	for rows.Next() {
		var teamID, source, tags string
		var signInDue bool
		if err := rows.Scan(&teamID, &source, &tags, &signInDue); err != nil {
			return ConfigMachineRuleView{}, err
		}
		d, errs := policy.Parse([]byte(source))
		if len(errs) > 0 {
			continue // stored policies passed validation; an unparsable one picks nothing
		}
		rule, target, ok := d.ConfigSyncFor(strings.Fields(tags))
		if !ok {
			continue
		}
		if allowOther := rule.AllowOtherRepository == nil || *rule.AllowOtherRepository; !view.Matched || view.AllowOtherRepository && !allowOther {
			view = ConfigMachineRuleView{Matched: true, TeamID: teamID, Target: target, Repository: rule.Repository, Branch: rule.Branch, State: "connect_on_apply",
				AllowOtherRepository: allowOther, Sync: rule.Sync, signInDue: signInDue}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return ConfigMachineRuleView{}, err
	}
	if !view.Matched {
		return view, nil
	}
	if view.Branch == "" {
		view.Branch = "main"
	}
	if view.TeamID != "" {
		if view.RepositoryID, err = teamRepositoryForRule(ctx, store, userID, view); err != nil {
			return ConfigMachineRuleView{}, err
		}
		view.ReadOnly = view.RepositoryID != ""
		if view.ReadOnly && view.signInDue {
			view.RepositoryID = ""
			return view, nil
		}
	}
	if view.RepositoryID == "" {
		err = store.SQL().QueryRowContext(ctx, `SELECT id FROM control_config_repositories
WHERE owner_user_id=$1 AND state='active' AND credential_capability IS DISTINCT FROM $4 AND (external_ref=$2 OR clone_url=$2) AND default_branch=$3
ORDER BY created_at, id LIMIT 1`, userID, view.Repository, view.Branch, teamRepositoryCapability).Scan(&view.RepositoryID)
		if errors.Is(err, sql.ErrNoRows) {
			return view, nil
		}
		if err != nil {
			return ConfigMachineRuleView{}, err
		}
	}
	view.State = "connected"
	return view, nil
}
