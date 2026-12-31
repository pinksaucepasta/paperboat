package teams

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// Groups of the team's identity provider in the policy file (policy.ProviderGroup): those its directory sent (team_scim_groups,
// also what is read from Google), or without one those named at sign-in. Their people stand in workspace_policy_groups like
// those of a group written by hand, so every check reads them the same way.

// goneMark starts the row that says that the provider has a stored group no more; no group has such a name.
const goneMark = "gone:"

// signInGroupsSQL: the groups of team $1 are those named at sign-in.
const signInGroupsSQL = `(NOT EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1) AND EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND live AND kind<>'google'))`

// policyFileSQL is one row: the stored file, the provider's groups, whether they come from sign-in, and the team's domains.
const policyFileSQL = `coalesce((SELECT source FROM workspace_policies WHERE team_id=$1),''),
 coalesce((SELECT jsonb_agg(jsonb_build_object('ID',g.id,'Name',g.name) ORDER BY g.id,g.name) FROM (
  SELECT id,name FROM team_scim_groups WHERE team_id=$1
  UNION SELECT '',n.name FROM (SELECT unnest(groups_tested) FROM team_oidc_providers WHERE team_id=$1 AND live UNION SELECT unnest(groups) FROM team_company_identities WHERE team_id=$1) n(name) WHERE ` + signInGroupsSQL + `) g),'[]'),
 ` + signInGroupsSQL + `,ARRAY(SELECT lower(domain) FROM team_sso_domains WHERE team_id=$1 ORDER BY 1)`

// providerPeopleSQL are the people of the groups $2 (a directory's IDs) and $3 (names at sign-in) who are in team $1. Somebody
// whom the provider lists twice is in the groups of both entries. Who is not linked to an entry (the owner never is, nor who was
// invited by hand and is in no mapped group) is found by an address that they proved or their company sign-in gave: a deny is
// about them too.
var providerPeopleSQL = `WITH addresses AS (
  SELECT m.account_id,lower(u.primary_email) AS email FROM team_members m JOIN users u ON u.id=m.account_id WHERE m.team_id=$1 AND m.active AND ` + AddressCountsSQL("$1") + `
  UNION SELECT account_id,lower(email) FROM team_company_identities WHERE team_id=$1),
 people AS (
  SELECT e.id,m.account_id FROM team_members m JOIN team_scim_users l ON l.team_id=m.team_id AND l.id=m.directory_user_id
   JOIN team_scim_users e ON e.team_id=l.team_id AND e.email=l.email AND (e.id=l.id OR l.email<>'') WHERE m.team_id=$1 AND m.active AND e.active
  UNION SELECT e.id,m.account_id FROM team_members m JOIN addresses a ON a.account_id=m.account_id JOIN team_scim_users e ON e.team_id=m.team_id AND e.email=a.email AND e.active AND e.email<>''
   WHERE m.team_id=$1 AND m.active AND NOT EXISTS(SELECT 1 FROM team_scim_users l WHERE l.team_id=m.team_id AND l.id=m.directory_user_id))
 SELECT g.group_id,'',p.account_id FROM team_scim_members g JOIN people p ON p.id=g.user_id WHERE g.team_id=$1 AND g.group_id=ANY($2)
 UNION SELECT '',n.name,i.account_id FROM team_company_identities i JOIN team_members m ON m.team_id=i.team_id AND m.account_id=i.account_id AND m.active
  CROSS JOIN LATERAL unnest(i.groups) n(name) WHERE i.team_id=$1 AND i.groups_state='known' AND n.name=ANY($3) AND ` + signInGroupsSQL + ` ORDER BY 1,2,3`

// providerGroupsTx completes inv.ProviderGroups, which holds the groups the provider has: with those that the stored file still
// names, and with the people of every group that it or a draft names.
func providerGroupsTx(ctx context.Context, tx *db.Tx, team string, inv *policy.Inventory, signIn bool, stored string, drafts []string) error {
	for i, g := range inv.ProviderGroups {
		if g.ID == "" {
			inv.ProviderGroups[i].ID = policy.SignInGroup + url.PathEscape(g.Name)
		}
	}
	for _, g := range policy.StoredProviderGroups([]byte(stored)) {
		if slices.ContainsFunc(inv.ProviderGroups, func(known policy.ProviderGroup) bool { return known.ID == g.ID }) {
			continue
		}
		// Nobody has a sign-in group right now; that does not mean that it is gone.
		if escaped, named := strings.CutPrefix(g.ID, policy.SignInGroup); named && signIn {
			if name, err := url.PathUnescape(escaped); err == nil {
				g.Name, g.Gone = name, false
			}
		}
		inv.ProviderGroups = append(inv.ProviderGroups, g)
	}
	ids := inv.ProviderGroupIDs(append([]string{stored}, drafts...)...)
	if len(ids) == 0 {
		return nil
	}
	at, sent, named := map[string]int{}, []string{}, []string{}
	for i, g := range inv.ProviderGroups {
		if !slices.Contains(ids, g.ID) {
			continue
		}
		at[g.ID] = i
		if strings.HasPrefix(g.ID, policy.SignInGroup) {
			named = append(named, g.Name)
		} else {
			sent = append(sent, g.ID)
		}
	}
	rows, err := tx.Query(ctx, providerPeopleSQL, team, sent, named)
	if err != nil {
		return err
	}
	var id, name, account string
	if _, err = pgx.ForEachRow(rows, []any{&id, &name, &account}, func() error {
		if id == "" {
			id = policy.SignInGroup + url.PathEscape(name)
		}
		if i, ok := at[id]; ok && !inv.ProviderGroups[i].Gone {
			inv.ProviderGroups[i].Accounts = append(inv.ProviderGroups[i].Accounts, account)
		}
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT i.account_id FROM team_company_identities i JOIN team_members m ON m.team_id=i.team_id AND m.account_id=i.account_id AND m.active WHERE i.team_id=$1 AND i.groups_state='left_out' ORDER BY 1`, team)
	if err != nil {
		return err
	}
	if inv.Unlisted, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	// Who was in them until now: for a group that is gone, for who left the team, and for whose groups were not read since
	// (another provider was set up, or they disconnected it) and who so stays in their groups until the next one says otherwise.
	rows, err = tx.Query(ctx, `SELECT g.group_name,g.account_id,m.account_id IS NOT NULL,EXISTS(SELECT 1 FROM team_company_identities i WHERE i.team_id=p.team_id AND i.account_id=g.account_id AND i.groups_state<>'never') FROM workspace_policies p JOIN workspace_policy_groups g ON g.policy_id=p.id
	 LEFT JOIN team_members m ON m.team_id=p.team_id AND m.account_id=g.account_id AND m.active WHERE p.team_id=$1 AND (g.group_name LIKE 'group:#%' OR g.group_name='`+policy.UnlistedGroup+`') ORDER BY 1,2`, team)
	if err != nil {
		return err
	}
	var here, read bool
	_, err = pgx.ForEachRow(rows, []any{&name, &account, &here, &read}, func() error {
		if name == policy.UnlistedGroup {
			if !here {
				inv.UnlistedLeft = append(inv.UnlistedLeft, account)
			} else if !read {
				inv.Unlisted = append(inv.Unlisted, account)
			}
			return nil
		}
		stored, _, _ := strings.Cut(strings.TrimPrefix(name, "group:#"), " ")
		i, ok := at[stored]
		if !ok {
			return nil
		}
		if g := &inv.ProviderGroups[i]; !here {
			g.Left = append(g.Left, account)
		} else if g.Gone || !read && strings.HasPrefix(g.ID, policy.SignInGroup) {
			g.Accounts = append(g.Accounts, account)
		}
		return nil
	})
	return err
}

// storedGroups are the rows of workspace_policy_groups for s: of its groups, of the people whose machines join at once, and a
// mark for each group that the provider has no more. An account that starts with * stands for members alike (policyInventoryForTx).
func storedGroups(s policy.Stored) map[string][]string {
	out := map[string][]string{approveExceptGroup: s.ApproveExcept}
	maps.Copy(out, s.Groups)
	for _, id := range s.GoneGroups {
		out[goneMark+id] = []string{""}
	}
	for name, accounts := range out {
		accounts = slices.DeleteFunc(slices.Clone(accounts), func(a string) bool { return strings.HasPrefix(a, "*") })
		slices.Sort(accounts)
		if out[name] = slices.Compact(accounts); len(accounts) == 0 {
			delete(out, name)
		}
	}
	return out
}

// GroupNotice is a group of the provider in a team's policy that the admins must hear about: it is Gone, or a deny is about it
// and nobody is in it any more.
type GroupNotice struct {
	Name string
	Gone bool
}

// FollowProviderGroupsTx makes the policy of a team follow its provider: who is in the groups that the file names, what they
// are called, and which are gone. It reaches open connections as a saved policy does. Cheap where nothing changed; the caller
// holds the team's lock.
func FollowProviderGroupsTx(ctx context.Context, tx *db.Tx, team string) ([]GroupNotice, error) {
	var names bool
	err := tx.QueryRow(ctx, `SELECT source LIKE '%group:#%' FROM workspace_policies WHERE team_id=$1`, team).Scan(&names)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !names {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return followPolicyTx(ctx, tx, Workspace{TeamID: team}, "", "A group was renamed at the identity provider")
}

// followPolicyTx brings the stored policy up to what the workspace is now. A reference that is gone or has another name makes
// a new version, with message; other people in a provider's group change only the rows, since the file says the same.
func followPolicyTx(ctx context.Context, tx *db.Tx, w Workspace, actor, message string) ([]GroupNotice, error) {
	cur, err := policyTx(ctx, tx, w)
	if err != nil {
		return nil, err
	}
	inv, others, err := policyInventoryForTx(ctx, tx, w, cur.source, []string{})
	if err != nil {
		return nil, err
	}
	ext := external(cur.source, inv)
	internal, err := policy.Internalize(ext, inv)
	if err != nil {
		return nil, err
	}
	used := inv.ProviderGroupIDs(cur.source)
	changed := string(internal) != cur.source
	if !changed && len(used) == 0 {
		return nil, nil
	}
	next := compileStored(cur.source, inv)
	before, err := groupRowsTx(ctx, tx, cur.id)
	if err != nil {
		return nil, err
	}
	after := storedGroups(next.Store())
	if changed {
		_, _, err = savePolicyTx(ctx, tx, w, config.WorkspacePolicy{}, policySave{actor: actor, source: ext, message: message, kind: "rewritten", confirmed: true, inv: &inv, others: others})
	} else if !maps.EqualFunc(before, after, slices.Equal) {
		err = enforceGroupsTx(ctx, tx, w, cur.id, next, inv)
	}
	if err != nil {
		return nil, err
	}
	var notices []GroupNotice
	for _, g := range inv.ProviderGroups {
		if !slices.Contains(used, g.ID) {
			continue
		}
		had := false
		for name, people := range before {
			had = had || strings.HasPrefix(name, "group:#"+g.ID+" ") && len(people) > 0
		}
		if g.Gone && before[goneMark+g.ID] == nil {
			notices = append(notices, GroupNotice{Name: g.Name, Gone: true})
		} else if !g.Gone && had && len(g.Accounts) == 0 && policy.DeniesProviderGroup([]byte(cur.source), g.ID) {
			notices = append(notices, GroupNotice{Name: g.Name})
		}
	}
	return notices, nil
}

func groupRowsTx(ctx context.Context, tx *db.Tx, policyID int64) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `SELECT group_name,account_id FROM workspace_policy_groups WHERE policy_id=$1`, policyID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var name, account string
	if _, err = pgx.ForEachRow(rows, []any{&name, &account}, func() error {
		out[name] = append(out[name], account)
		return nil
	}); err != nil {
		return nil, err
	}
	for _, accounts := range out {
		slices.Sort(accounts)
	}
	return out, nil
}

// enforceGroupsTx stores the rows again for a file that says the same, and ends and refreshes what a new version would. There
// is no new version: nobody changed the file, and an open editor must not lose to every change in a company's directory.
func enforceGroupsTx(ctx context.Context, tx *db.Tx, w Workspace, policyID int64, next policy.Compiled, inv policy.Inventory) error {
	if err := applyRowsTx(ctx, tx, w, policyID, next, inv); err != nil {
		return err
	}
	// The triggers on version run for the column, also when it stays the same; two ask for another one and are called here.
	if _, err := tx.Exec(ctx, `UPDATE workspace_policies SET version=version WHERE id=$1`, policyID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT paperboat.publish_team_hosts_peer_network($1),paperboat.publish_team_recording_policy(ARRAY[$1::text])`, w.TeamID); err != nil {
		return err
	}
	if err := advance(ctx, tx, w.TeamID); err != nil {
		return err
	}
	return dropLostKeysTx(ctx, tx, w.TeamID, true)
}

// readNewGroupsTx has Google asked at once who is in a group that the file names for the first time: only the members of groups
// that something is decided by are read (PolicyGroups).
func readNewGroupsTx(ctx context.Context, tx *db.Tx, team, before, after string) error {
	had := policy.StoredProviderGroups([]byte(before))
	if !slices.ContainsFunc(policy.StoredProviderGroups([]byte(after)), func(g policy.ProviderGroup) bool {
		return !slices.ContainsFunc(had, func(known policy.ProviderGroup) bool { return known.ID == g.ID })
	}) {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE team_google_directory SET due_at=now(),mapped_at=clock_timestamp() WHERE team_id=$1`, team)
	return err
}

// PolicyGroups are the IDs of the provider's groups that the team's policy names.
func PolicyGroups(ctx context.Context, database *db.DB, team string) (ids []string, err error) {
	var source string
	err = database.Pool().QueryRow(ctx, `SELECT source FROM paperboat.workspace_policies WHERE team_id=$1`, team).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	for _, g := range policy.StoredProviderGroups([]byte(source)) {
		ids = append(ids, g.ID)
	}
	return ids, err
}

// notCoveredShown are the names in a warning about people whose groups are not known yet.
const notCoveredShown = 5

// policyWarningsTx is what whoever reads or saves the file must know: a rule names a group at sign-in, and these people never
// signed in at the company, or not since something asks for groups, so nobody knows whether they are in it.
func policyWarningsTx(ctx context.Context, tx *db.Tx, team, source string) ([]string, error) {
	if team == "" || !slices.ContainsFunc(policy.StoredProviderGroups([]byte(source)), func(g policy.ProviderGroup) bool { return strings.HasPrefix(g.ID, policy.SignInGroup) }) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(nullif(u.display_name,''),u.primary_email),count(*) OVER () FROM team_members m JOIN users u ON u.id=m.account_id
	 LEFT JOIN team_company_identities i ON i.team_id=m.team_id AND i.account_id=m.account_id WHERE m.team_id=$1 AND m.active AND coalesce(i.groups_state,'never')='never' AND `+signInGroupsSQL+` ORDER BY 1,u.id LIMIT $2`, team, notCoveredShown)
	if err != nil {
		return nil, err
	}
	var names []string
	var name string
	var all int
	if _, err = pgx.ForEachRow(rows, []any{&name, &all}, func() error {
		names = append(names, name)
		return nil
	}); err != nil || all == 0 {
		return nil, err
	}
	text := "Not covered until they sign in at your company: " + strings.Join(names, ", ")
	if more := all - len(names); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return []string{text}, nil
}
