package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Groups that a team's own provider names at sign-in. A mapped group puts somebody into the team with its role; being in none
// takes only people out whom a group put in. With SCIM on, the groups at sign-in mean nothing.

const (
	SourceSCIM   = "scim"
	SourceSignIn = "sign_in"
)

// groupsMappedSQL: groups at sign-in count in team t, and one of them gives a role or stands in the policy file.
const groupsMappedSQL = `(NOT EXISTS(SELECT 1 FROM paperboat.team_scim s WHERE s.team_id=t.team_id) AND (EXISTS(SELECT 1 FROM paperboat.team_directory_group_roles g WHERE g.team_id=t.team_id)
 OR EXISTS(SELECT 1 FROM paperboat.workspace_policies p WHERE p.team_id=t.team_id AND p.source LIKE '%group:#in:%')))`

// roleOfGroupsSQL is the highest role that the groups (an array expression) give in the team, or NULL.
func roleOfGroupsSQL(team, groups string) string {
	return `(SELECT g.role FROM paperboat.team_directory_group_roles g WHERE g.team_id=` + team + ` AND g.group_id=ANY(` + groups + `) ORDER BY array_position(ARRAY['admin','billing','auditor','member'],g.role) LIMIT 1)`
}

// withGroups is the registration for one trip: it asks for groups where they count, or in a test where the provider has any.
func (s *Service) withGroups(ctx context.Context, p OIDCProvider, team string, test bool) (oidclogin.Provider, error) {
	out := p.registration(s.callbackURL(team))
	if p.Kind == KindGoogle || test {
		out.Groups = p.Kind != KindGoogle
		return out, nil
	}
	err := s.db.Pool().QueryRow(ctx, `SELECT `+groupsMappedSQL+` FROM paperboat.teams t WHERE t.team_id=$1`, team).Scan(&out.Groups)
	return out, err
}

func (in *companySignIn) testedGroupsTx(ctx context.Context, tx *db.Tx) (*oidclogin.TestedGroups, error) {
	if in.provider.Kind == KindGoogle {
		return nil, nil
	}
	groups := in.person.Groups
	out := &oidclogin.TestedGroups{At: time.Now().UTC(), Sent: groups.Sent, Names: nonNil(groups.Names)}
	var names any
	if groups.Sent {
		names = out.Names
	}
	_, err := tx.Exec(ctx, `UPDATE team_oidc_providers SET groups_tested_at=$2,groups_tested=$3,groups_problem=NULLIF($4,'') WHERE team_id=$1 AND live`, in.team, out.At, names, groups.Problem)
	return out, err
}

// groupRoleTx finds what the person's groups give, before an account is made for somebody who may not enter.
func (in *companySignIn) groupRoleTx(ctx context.Context, tx *db.Tx) error {
	in.role = ""
	if in.person.Groups.Problem != "" {
		return nil
	}
	return tx.QueryRow(ctx, `SELECT coalesce(CASE WHEN `+groupsMappedSQL+` THEN `+roleOfGroupsSQL("t.team_id", "$2::text[]")+` END,'') FROM teams t WHERE t.team_id=$1`, in.team, nonNil(in.person.Groups.Names)).Scan(&in.role)
}

// followGroupsTx keeps the person's groups and applies them to a member whom a group put in: another role, or out of the
// team (gone). Where the groups could not be read, nothing changes and the admins see why. Where the provider says that it left
// them out, their role and membership stay, but in the policy file the older ones allow nothing more, and every deny on a group
// at sign-in is about them.
func (in *companySignIn) followGroupsTx(ctx context.Context, tx *db.Tx, account string) (gone bool, err error) {
	var mapped bool
	if err = tx.QueryRow(ctx, `SELECT `+groupsMappedSQL+` FROM teams t WHERE t.team_id=$1`, in.team).Scan(&mapped); err != nil || in.provider.Kind == KindGoogle { // Google names no groups, which says nothing
		return false, err
	}
	if !mapped {
		// Nothing asked for groups: an answer from before counts for what was mapped then, and is nobody's word on what comes later.
		if gone, err = applyGroupsTx(ctx, tx, in.team, account); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE team_company_identities SET groups_state='never' WHERE team_id=$1 AND issuer=$2 AND subject=$3 AND groups_state='known'`, in.team, in.provider.Issuer, in.person.Subject)
		return gone, err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_oidc_providers SET groups_problem=NULLIF($2,'') WHERE team_id=$1 AND live AND groups_problem IS DISTINCT FROM NULLIF($2,'')`, in.team, in.person.Groups.Problem); err != nil {
		return false, err
	}
	if in.person.Groups.Problem != "" {
		if !in.person.Groups.LeftOut {
			return false, nil
		}
		if _, err = tx.Exec(ctx, `UPDATE team_company_identities SET groups_state='left_out' WHERE team_id=$1 AND issuer=$2 AND subject=$3`, in.team, in.provider.Issuer, in.person.Subject); err != nil {
			return false, err
		}
		// Once for these settings of the provider.
		return false, in.tellTx(ctx, tx, in.team, fmt.Sprintf("groups-left-out:%s:%d", in.team, in.provider.ChangedAt.Unix()), "Your sign-in provider leaves out somebody’s groups", func(name string) string {
			return fmt.Sprintf("Somebody who signed in to %s is in too many groups for your provider to list them. Every deny rule on a group of your sign-in is about them now, and allow rules on such groups are not. Their role stays. "+
				"Set your provider to send only the groups assigned to the application.", name)
		})
	}
	if err = in.keepGroupsTx(ctx, tx); err != nil {
		return false, err
	}
	return applyGroupsTx(ctx, tx, in.team, account)
}

func (in *companySignIn) keepGroupsTx(ctx context.Context, tx *db.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE team_company_identities SET groups=$4,groups_state='known' WHERE team_id=$1 AND issuer=$2 AND subject=$3`, in.team, in.provider.Issuer, in.person.Subject, nonNil(in.person.Groups.Names))
	return err
}

// groupMembersSQL is the members whom a group put in, never the owner: the role they have, the one their stored groups give (a
// team that takes everybody from its company keeps them as an ordinary member, or with the role it gave them by hand), and whether a provider still names groups.
// Somebody whose groups are not known now, or whose connection to the company is gone, stays as they are until they sign in there again.
var groupMembersSQL = `SELECT m.team_id,m.account_id,m.role AS now_role,coalesce(` + roleOfGroupsSQL("i.team_id", "i.groups") + `,CASE WHEN t.sso_jit THEN CASE WHEN m.directory_role_kept THEN m.role ELSE 'member' END END,'') AS wanted,p.team_id IS NOT NULL AS live,
 m.directory_role_kept AND ` + roleOfGroupsSQL("i.team_id", "i.groups") + ` IS NOT NULL AS named,m.directory_role_kept
 FROM paperboat.team_members m JOIN paperboat.teams t USING(team_id) LEFT JOIN paperboat.team_oidc_providers p ON p.team_id=m.team_id AND p.live AND p.kind<>'google'
 LEFT JOIN paperboat.team_company_identities i ON i.team_id=m.team_id AND i.account_id=m.account_id
 WHERE m.active AND t.deleted_at IS NULL AND m.directory_user_id='grp:'||m.account_id AND t.owner_account<>m.account_id AND (i.groups_state='known' OR p.team_id IS NULL)`

// applyGroupsTx makes one member whom a group put in what their stored groups say now. Without a provider that names
// groups nothing manages them any more.
func applyGroupsTx(ctx context.Context, tx *db.Tx, team, account string) (gone bool, err error) {
	var now, role string
	var live, named, kept bool
	err = tx.QueryRow(ctx, groupMembersSQL+` AND m.team_id=$1 AND m.account_id=$2`, team, account).Scan(nil, nil, &now, &role, &live, &named, &kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // added by hand, no member, or not connected to the company now
	}
	switch {
	case err != nil:
		return false, err
	case !live:
		_, err = tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL WHERE team_id=$1 AND account_id=$2`, team, account)
		return false, err
	case kept && !named && role == now:
		return false, nil // no group gives a role, the team did
	}
	return teams.FollowGroupTx(ctx, tx, team, account, role)
}

// syncGroups applies a changed mapping to the people whom a group put in, by the groups of their last sign-in.
func (s *Service) syncGroups(ctx context.Context) error {
	rows, err := s.db.Pool().Query(ctx, `SELECT team_id,account_id FROM (`+groupMembersSQL+`) m WHERE NOT live OR now_role<>wanted OR named ORDER BY 1,2 LIMIT $1`, scimBatch)
	if err != nil {
		return err
	}
	type member struct{ Team, Account string }
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[member])
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range due {
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, m.Team); err != nil {
				return err
			}
			_, err := applyGroupsTx(ctx, tx, m.Team, m.Account)
			return err
		}); err != nil {
			errs = append(errs, fmt.Errorf("groups of %s in team %s: %w", m.Account, m.Team, err))
		}
	}
	return errors.Join(errs...)
}

// removedAddressSQL is how team_directory_removed keeps an address (SQL expression) of the team whose team_scim row is k.
func removedAddressSQL(email string) string {
	return `sha256(k.removed_key||convert_to(paperboat.canonical_email_address(` + email + `),'UTF8'))`
}

// accessOffSQL: the company's directory turned off or deleted the person with this account, or with the address email (SQL
// expressions), and lists them nowhere else as active.
func accessOffSQL(team, account, email string) string {
	return `coalesce((SELECT NOT bool_or(s.active) FROM (SELECT lower(` + email + `)
 UNION ALL SELECT lower(primary_email) FROM paperboat.users WHERE id=` + account + ` UNION ALL SELECT lower(email) FROM paperboat.team_company_identities WHERE team_id=` + team + ` AND account_id=` + account + `) a(email)
 CROSS JOIN LATERAL (SELECT d.active FROM paperboat.team_scim_users d WHERE d.team_id=` + team + ` AND d.email<>'' AND d.email=a.email
  UNION ALL SELECT false FROM paperboat.team_scim k JOIN paperboat.team_directory_removed r ON r.team_id=k.team_id AND r.address=` + removedAddressSQL("a.email") + ` WHERE k.team_id=` + team + `) s),false)`
}

// notWantedSQL: "Only people in mapped groups" is on for the directory of team t, and by it the person is in none.
func notWantedSQL(account, email string) string {
	return `(t.directory_mapped_only AND EXISTS(SELECT 1 FROM paperboat.team_scim s WHERE s.team_id=t.team_id) AND NOT EXISTS(SELECT 1 FROM paperboat.team_scim_users s
 JOIN paperboat.team_scim_members g ON g.team_id=s.team_id AND g.user_id=s.id JOIN paperboat.team_directory_group_roles r ON r.team_id=g.team_id AND r.group_id=g.group_id
 WHERE s.team_id=t.team_id AND s.active AND s.email<>'' AND s.email IN (SELECT lower(` + email + `)
 UNION ALL SELECT lower(primary_email) FROM paperboat.users WHERE id=` + account + ` UNION ALL SELECT lower(email) FROM paperboat.team_company_identities WHERE team_id=t.team_id AND account_id=` + account + `)))`
}

// joinsAsTx says how somebody who signed in at the company joins: with the role of their groups, or as anybody from there (""),
// or that they may not.
func joinsAsTx(ctx context.Context, tx *db.Tx, team, account string) (string, error) {
	var role string
	var everybody, off bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(CASE WHEN `+groupsMappedSQL+` THEN (SELECT `+roleOfGroupsSQL("i.team_id", "i.groups")+` FROM team_company_identities i WHERE i.team_id=t.team_id AND i.account_id=$2 AND i.groups_state='known') END,''),t.sso_jit AND NOT `+notWantedSQL("$2", "''")+`,
	 `+accessOffSQL("t.team_id", "$2", "''")+` FROM teams t WHERE t.team_id=$1`, team, account).Scan(&role, &everybody, &off); err != nil {
		return "", err
	}
	switch {
	case off:
		return "", ErrAccessOff
	case role == "" && !everybody:
		return "", ErrNoAccess
	}
	return role, nil
}

// admitByGroupTx makes somebody a member who signed in at the company: by their groups, or because the team takes everybody.
func admitByGroupTx(ctx context.Context, tx *db.Tx, team, account string) error {
	role, err := joinsAsTx(ctx, tx, team, account)
	if err != nil {
		return err
	}
	if role != "" {
		_, err = teams.ProvisionMemberTx(ctx, tx, team, account, role, teams.GroupLink(account), "")
	} else {
		_, err = teams.ProvisionMemberTx(ctx, tx, team, account, "member", "", account)
	}
	return err
}

// readSignInGroupsTx adds the groups the team's own provider sent: those mapped, of the last test, and of the people here.
func readSignInGroupsTx(ctx context.Context, tx *db.Tx, team string, out *DirStatus) error {
	var problem *string
	var at *time.Time
	var tested []string
	err := tx.QueryRow(ctx, `SELECT groups_tested_at,groups_tested,groups_problem FROM team_oidc_providers WHERE team_id=$1 AND kind<>'google' ORDER BY live DESC LIMIT 1`, team).Scan(&at, &tested, &problem)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	out.Source = SourceSignIn
	if at != nil {
		out.Tested = &oidclogin.TestedGroups{At: *at, Sent: tested != nil, Names: nonNil(tested)}
	}
	if problem != nil {
		out.Error = *problem
	}
	rows, err := tx.Query(ctx, `WITH seen AS (SELECT name,count(*) AS people FROM team_company_identities i, unnest(i.groups) name WHERE i.team_id=$1 GROUP BY name),
	 names AS (SELECT group_id AS name FROM team_directory_group_roles WHERE team_id=$1 UNION SELECT unnest($2::text[]) UNION SELECT name FROM seen)
	 SELECT n.name,n.name,coalesce(r.role,''),coalesce(s.people,0)::int FROM names n LEFT JOIN seen s USING(name) LEFT JOIN team_directory_group_roles r ON r.team_id=$1 AND r.group_id=n.name
	 ORDER BY r.role IS NULL,lower(n.name) LIMIT 1000`, team, nonNil(tested))
	if err != nil {
		return err
	}
	out.Groups, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GroupRole])
	return err
}
