package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// An agent acts for its person in every workspace of theirs, so it is also an agent of each team they are in. There the
// person approves it once when the team requires its company sign-in (paperboat.team_member_sso_ok), and the team's owner and
// admins can remove it. A removed one stays out of that team until its person connects it anew.

// TeamAgent is a connected agent of one member, as the team sees it: never what its person allowed it.
type TeamAgent struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	AccountID   string    `json:"account_id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	ConnectedAt time.Time `json:"connected_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	// NeedsApproval: the team requires its company sign-in and the agent's person has not approved it after one.
	NeedsApproval bool `json:"needs_approval"`
	Mine          bool `json:"mine"`
}

const teamAgentsSQL = ` FROM mcp_authorizations a JOIN team_members m ON m.team_id=$1 AND m.account_id=a.user_id AND m.active
 JOIN teams t ON t.team_id=m.team_id JOIN users u ON u.id=a.user_id LEFT JOIN team_agents x ON x.team_id=m.team_id AND x.consent_id=a.consent_id
 WHERE a.revoked_at IS NULL AND a.created_at>$2 AND x.removed_at IS NULL AND (a.user_id=$3 OR $4)`

const teamAgentColumns = `a.consent_id,coalesce(a.client_name,''),a.user_id,u.primary_email,u.display_name,a.created_at,a.last_used_at,
 t.sso_required AND t.owner_account<>a.user_id AND NOT m.sso_exempt AND x.approved_at IS NULL,a.user_id=$3`

// TeamAgents pages the connected agents of the team's members, newest first: the caller's own, and everybody's for its owner
// and admins.
func (a *Authorizer) TeamAgents(ctx context.Context, actor, team string, limit, offset int) (agents []TeamAgent, total int, err error) {
	err = a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		agents = []TeamAgent{}
		admin, err := teamAdminTx(ctx, tx, actor, team)
		if err != nil {
			return err
		}
		since := a.now().Add(-a.MaxAge)
		if err = tx.QueryRow(ctx, `SELECT count(*)`+teamAgentsSQL, team, since, actor, admin).Scan(&total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+teamAgentColumns+teamAgentsSQL+` ORDER BY a.created_at DESC,a.consent_id LIMIT $5 OFFSET $6`, team, since, actor, admin, limit, offset)
		if err != nil {
			return err
		}
		agents, err = pgx.AppendRows(agents, rows, pgx.RowToStructByPos[TeamAgent])
		return err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list the team's AI agents: %w", err)
	}
	return agents, total, nil
}

func teamAdminTx(ctx context.Context, tx *db.Tx, actor, team string) (admin bool, err error) {
	if err = workspace.ValidateTx(ctx, tx, actor, workspace.Scope{ID: team, TeamID: team}); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams t JOIN team_members m USING(team_id)
 WHERE t.team_id=$1 AND m.account_id=$2 AND m.active AND (m.role='admin' OR t.owner_account=$2))`, team, actor).Scan(&admin)
	return admin, err
}

// ApproveForTeam is a person's word for their own agent in a team that requires the company sign-in, right after one.
func (a *Authorizer) ApproveForTeam(ctx context.Context, actor, team, id string) (agent TeamAgent, err error) {
	err = a.teamAgent(ctx, actor, team, id, func(ctx context.Context, tx *db.Tx, found TeamAgent) error {
		agent = found
		if !agent.Mine {
			return ErrNotFound
		}
		if !agent.NeedsApproval {
			return nil
		}
		tag, err := tx.Exec(ctx, `INSERT INTO team_agents(team_id,consent_id,account_id,approved_at) SELECT $1,$2,$3,now() WHERE team_signed_in($1,$3)
 ON CONFLICT (team_id,consent_id) DO UPDATE SET approved_at=EXCLUDED.approved_at`, team, id, actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return workspace.ErrSSORequired
		}
		agent.NeedsApproval = false
		return a.auditTeamAgent(ctx, tx, actor, team, "agent.approved", agent)
	})
	return agent, err
}

// RemoveFromTeam keeps an agent out of the team: by an owner or admin, or by its own person.
func (a *Authorizer) RemoveFromTeam(ctx context.Context, actor, team, id string) error {
	return a.teamAgent(ctx, actor, team, id, func(ctx context.Context, tx *db.Tx, agent TeamAgent) error {
		if _, err := tx.Exec(ctx, `INSERT INTO team_agents(team_id,consent_id,account_id,removed_at) VALUES($1,$2,$3,now())
 ON CONFLICT (team_id,consent_id) DO UPDATE SET removed_at=now(),approved_at=NULL`, team, id, agent.AccountID); err != nil {
			return err
		}
		return a.auditTeamAgent(ctx, tx, actor, team, "agent.removed", agent)
	})
}

// teamAgent runs change with the agent id as actor may see it in the team; ErrNotFound for any other.
func (a *Authorizer) teamAgent(ctx context.Context, actor, team, id string, change func(context.Context, *db.Tx, TeamAgent) error) error {
	err := a.DB.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		admin, err := teamAdminTx(ctx, tx, actor, team)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+teamAgentColumns+teamAgentsSQL+` AND a.consent_id=$5 FOR UPDATE OF a`, team, a.now().Add(-a.MaxAge), actor, admin, id)
		if err != nil {
			return err
		}
		agent, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[TeamAgent])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return change(ctx, tx, agent)
	})
	if err != nil {
		return fmt.Errorf("change the team's AI agent: %w", err)
	}
	return nil
}

func (a *Authorizer) auditTeamAgent(ctx context.Context, tx *db.Tx, actor, team, event string, agent TeamAgent) error {
	return a.Audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event, ResourceType: "team", ResourceID: team,
		Metadata: map[string]any{"team_id": team, "authorization_id": agent.ID, "client_name": agent.Name, "target_account": agent.AccountID}})
}
