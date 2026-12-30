package signin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Groups that a provider names at sign-in put people into teams with a role. A member somebody invited is never touched.

const maxGroupRoles = 500 // of one provider

// GroupRole gives everybody in the provider's group a team and a role.
type GroupRole struct {
	Group  string `json:"group"`
	TeamID string `json:"team_id"`
	Role   string `json:"role"`
}

// groupRolesSQL is what the groups of the account (an expression) give, over all its providers: teams with the highest role,
// and whether the provider $2 is one that gives it.
func groupRolesSQL(account string) string {
	return `SELECT g.team_id,(array_agg(g.role ORDER BY array_position(ARRAY['admin','auditor','member'],g.role)))[1] AS role,bool_or(g.provider_id=$2) AS here
 FROM paperboat.user_identities i JOIN paperboat.sign_in_provider_groups g ON i.provider='oidc:'||g.provider_id AND g.group_name=ANY(i.groups)
 WHERE i.user_id=` + account + ` GROUP BY g.team_id`
}

// followGroupsTx makes the account's memberships that groups gave equal to what its groups give now, and adds the ones that
// provider gives, which has just named them; "" adds none, so that nobody is put back into a team they left.
func (s *Service) followGroupsTx(ctx context.Context, tx *db.Tx, account, provider string) (full bool, err error) {
	rows, err := tx.Query(ctx, `WITH wanted AS (`+groupRolesSQL("$1")+`),
 managed AS (SELECT m.team_id,m.role FROM team_members m JOIN teams t USING(team_id) WHERE m.account_id=$1 AND m.active AND m.directory_user_id=$3 AND t.owner_account<>$1)
 SELECT team_id,coalesce(w.role,''),m.role IS NOT NULL FROM wanted w FULL JOIN managed m USING(team_id)
 WHERE m.role IS DISTINCT FROM w.role AND (m.role IS NOT NULL OR w.here AND NOT EXISTS(SELECT 1 FROM team_members h WHERE h.team_id=w.team_id AND h.account_id=$1 AND h.active)) ORDER BY team_id`,
		account, provider, teams.GroupLink(account))
	if err != nil {
		return false, err
	}
	type change struct {
		Team, Role string
		Member     bool
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[change])
	if err != nil {
		return false, err
	}
	for _, c := range due { // in the order of their ids, like every transaction that locks several teams
		if err = teams.LockTeam(ctx, tx, c.Team); err != nil {
			return false, err
		}
		if c.Member {
			_, err = teams.FollowGroupTx(ctx, tx, c.Team, account, c.Role)
		} else {
			var limit *teams.LimitError
			if err = teams.JoinByGroupTx(ctx, tx, c.Team, account, c.Role); errors.As(err, &limit) {
				full, err = true, nil
			}
		}
		if err != nil {
			return false, err
		}
	}
	return full, nil
}

// groupsTx keeps what the provider said about the groups of the account, and applies it. Where the groups could not be read,
// nothing changes and the admins see why.
func (s *Service) groupsTx(ctx context.Context, tx *db.Tx, p provider, account string, who person) error {
	if !p.mapped || !who.asked {
		return nil
	}
	problem := who.groups.Problem
	if problem == "" {
		if _, err := tx.Exec(ctx, `UPDATE user_identities SET groups=$3 WHERE user_id=$1 AND provider=$2`, account, who.identity.name(), append([]string{}, who.groups.Names...)); err != nil {
			return err
		}
		full, err := s.followGroupsTx(ctx, tx, account, p.id)
		if err != nil {
			return err
		}
		if full {
			problem = "Somebody was not added to a team because the team is full, or they are in too many teams."
		}
	}
	_, err := tx.Exec(ctx, `UPDATE sign_in_providers SET groups_problem=NULLIF($2,'') WHERE id=$1 AND groups_problem IS DISTINCT FROM NULLIF($2,'')`, p.id, problem)
	return err
}

// groupLetsInTx is whether a group of somebody without an account gives them a team here.
func groupLetsInTx(ctx context.Context, tx *db.Tx, p provider, who person) (yes bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sign_in_provider_groups g JOIN teams t USING(team_id) WHERE g.provider_id=$1 AND g.group_name=ANY($2::text[]) AND t.deleted_at IS NULL AND NOT t.suspended)`,
		p.id, append([]string{}, who.groups.Names...)).Scan(&yes)
	return yes, err
}

// SyncGroups applies a changed mapping to the people whom a group put into a team, by the groups of their last sign-in.
func (s *Service) SyncGroups(ctx context.Context) error {
	rows, err := s.Store.Pool().Query(ctx, `SELECT DISTINCT m.account_id FROM paperboat.team_members m JOIN paperboat.teams t USING(team_id)
 LEFT JOIN LATERAL (`+groupRolesSQL("m.account_id")+`) w ON w.team_id=m.team_id
 WHERE m.active AND m.directory_user_id='grp:'||m.account_id AND t.owner_account<>m.account_id AND m.role IS DISTINCT FROM w.role ORDER BY 1 LIMIT $1`, 100, "")
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	for _, account := range due {
		if err = s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := s.followGroupsTx(ctx, tx, account, "")
			return err
		}); err != nil {
			errs = append(errs, fmt.Errorf("groups of %s: %w", account, err))
		}
	}
	return errors.Join(errs...)
}

// SaveGroups replaces what the provider's groups give.
func (s *Service) SaveGroups(ctx context.Context, admin, id string, groups []GroupRole) (Provider, error) {
	if len(groups) > maxGroupRoles {
		return Provider{}, ErrInvalid
	}
	after := map[[2]string]string{}
	for _, g := range groups {
		key := [2]string{g.Group, g.TeamID}
		if _, twice := after[key]; twice || !oidclogin.GroupName(g.Group) || !teams.AssignableRole(g.Role) || g.Role == "billing" {
			return Provider{}, ErrInvalid
		}
		after[key] = g.Role
	}
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := scanProvider(tx.QueryRow(ctx, `SELECT `+providerColumns+` FROM sign_in_providers WHERE id=$1 FOR UPDATE`, id)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT group_name,team_id,role FROM sign_in_provider_groups WHERE provider_id=$1 ORDER BY 1,2`, id)
		if err != nil {
			return err
		}
		before, err := pgx.CollectRows(rows, pgx.RowToStructByPos[GroupRole])
		if err != nil {
			return err
		}
		had := map[[2]string]string{}
		changes := []audit.Change{}
		for _, g := range before {
			key := [2]string{g.Group, g.TeamID}
			had[key] = g.Role
			if after[key] == "" {
				if _, err = tx.Exec(ctx, `DELETE FROM sign_in_provider_groups WHERE provider_id=$1 AND group_name=$2 AND team_id=$3`, id, g.Group, g.TeamID); err != nil {
					return err
				}
				changes = append(changes, audit.Change{Field: "group " + g.Group + " in " + g.TeamID, Before: g.Role})
			}
		}
		for _, g := range groups {
			was := had[[2]string{g.Group, g.TeamID}]
			if was == g.Role {
				continue
			}
			tag, err := tx.Exec(ctx, `INSERT INTO sign_in_provider_groups(provider_id,group_name,team_id,role) SELECT $1,$2,team_id,$4 FROM teams WHERE team_id=$3 AND deleted_at IS NULL
 ON CONFLICT(provider_id,group_name,team_id) DO UPDATE SET role=EXCLUDED.role`, id, g.Group, g.TeamID, g.Role)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrTeamNotFound
			}
			change := audit.Change{Field: "group " + g.Group + " in " + g.TeamID, After: g.Role}
			if was != "" {
				change.Before = was
			}
			changes = append(changes, change)
		}
		if len(changes) == 0 {
			return nil
		}
		return adminEventTx(ctx, tx, admin, "sign_in.provider_changed", "sign_in_provider", id, changes...)
	})
	if err != nil {
		return Provider{}, err
	}
	return s.readProvider(ctx, id)
}

// TestProvider begins a trip that only shows which groups the provider sends. The provider may still be off.
func (s *Service) TestProvider(ctx context.Context, id string) (address, browser string, err error) {
	p, err := scanProvider(s.Store.Pool().QueryRow(ctx, `SELECT `+providerColumns+` FROM paperboat.sign_in_providers WHERE id=$1`, id))
	if err != nil {
		return "", "", err
	}
	address, browser, err = s.OIDC.Begin(ctx, s.Store.Pool(), s.client(p, purposeTest), oidclogin.Trip{ProviderID: id, Purpose: purposeTest})
	return address, browser, providerError(err)
}

func (s *Service) finishTest(ctx context.Context, p provider, who person) (Outcome, error) {
	out := oidclogin.TestedGroups{At: time.Now().UTC(), Sent: who.groups.Sent, Names: append([]string{}, who.groups.Names...)}
	var names any
	if out.Sent {
		names = out.Names
	}
	_, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.sign_in_providers SET groups_tested_at=$2,groups_tested=$3,groups_problem=NULLIF($4,'') WHERE id=$1 AND issuer=$5`, p.id, out.At, names, who.groups.Problem, p.issuer)
	return Outcome{State: StateTested, Groups: &out}, err
}
