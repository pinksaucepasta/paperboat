package tunnelstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// ErrTeamSubscriptionRequired reports a publication which would otherwise be
// created successfully but denied by the existing team forwarding entitlement.
var ErrTeamSubscriptionRequired = errors.New("an active team subscription is required to publish in this workspace")

// RequireWorkspacePublisherEntitlementTx is called under the team authority
// lock, after membership and host authorization and before any creation writes.
func RequireWorkspacePublisherEntitlementTx(ctx context.Context, tx *db.Tx, team string) error {
	if team == "" {
		return nil
	}
	var entitled bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.team_paid_entitled($1)`, team).Scan(&entitled); err != nil {
		return err
	}
	if !entitled {
		return ErrTeamSubscriptionRequired
	}
	return nil
}

// ErrMachineTeamLimit refuses a tunnel for one more team than a machine holds connections for. Its text is for the user.
var ErrMachineTeamLimit = fmt.Errorf("This machine already runs tunnels for %d teams. Delete or pause the tunnels of one of them, or use another machine.", runtimewire.MaximumTunnelTeams) //nolint:staticcheck // a sentence for the user

// RequireMachineTeamRoomTx keeps a machine within runtimewire.MaximumTunnelTeams teams besides the workspace it is in: it holds
// connections to the nodes of each of them. Two first tunnels at the same moment can pass together; the attachment logs the team it leaves out.
func RequireMachineTeamRoomTx(ctx context.Context, tx *db.Tx, team, machine string) error {
	if team == "" {
		return nil
	}
	var others int
	if err := tx.QueryRow(ctx, `SELECT count(DISTINCT t.owner_team_id) FROM paperboat.user_machines m JOIN paperboat.tunnels t ON t.created_by_host_id=m.id
 WHERE m.id=$2 AND m.owner_team_id IS DISTINCT FROM $1 AND t.owner_team_id<>$1 AND t.owner_team_id IS DISTINCT FROM m.owner_team_id
  AND t.deleted_at IS NULL AND t.desired_state='active'`, team, machine).Scan(&others); err != nil {
		return err
	}
	if others >= runtimewire.MaximumTunnelTeams {
		return ErrMachineTeamLimit
	}
	return nil
}

// DefaultLeaseAccessV1 is who can open a new temporary tunnel that names no access mode: the selected workspace's policy.
func (s *Store) DefaultLeaseAccessV1(ctx context.Context, account string) (string, error) {
	ws, _ := workspace.FromContext(ctx)
	access, err := teams.DefaultAccess(ctx, s.db, teams.Workspace{TeamID: ws.TeamID, Owner: account})
	return access.Tunnels, err
}

func nullableText(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}

// BindWorkspacePublisherTx records ownership's grant boundary in the same
// transaction as creation. It does not bind or grant access to the whole host.
func BindWorkspacePublisherTx(ctx context.Context, tx *db.Tx, team, kind, id, account string) error {
	if err := teams.CheckResourceCapTx(ctx, tx, team, kind); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,$2,$3,$4)`, team, kind, id, account); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,$3,$4,'use',1,true),($1,$2,$3,$4,'manage',1,true)`, team, account, kind, id)
	return err
}

func verifyWorkspaceLeaseMachine(ctx context.Context, q workspaceQuerier, actor, machine, mode string, requireOnline bool) (bool, error) {
	ws, selected := workspace.FromContext(ctx)
	if !selected {
		return verifyLeaseMachineAuthority(q.QueryRow(ctx, leaseMachineAuthoritySQL, actor, machine, requireOnline), mode)
	}
	return verifyLeaseMachineAuthority(q.QueryRow(ctx, `SELECT m.user_id<>$1 OR m.owner_team_id IS NOT NULL FROM paperboat.user_machines m WHERE m.id=$3 AND (NOT $4::boolean OR (m.state='online' AND m.online)) AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.configured_capabilities @> ARRAY['tunnel_host']::text[] AND paperboat.workspace_publisher_host_capability_allowed($1,$2,m.id,'tunnel_manage')`, actor, nullableText(ws.TeamID), machine, requireOnline), mode)
}

// ResolveWorkspaceResourceAccount authorizes the exact selected resource before
// exposing its persistence account to operation/event and domain consumers.
func (s *Store) ResolveWorkspaceResourceAccount(ctx context.Context, actor, kind, id string) (string, error) {
	return resolveWorkspaceResourceAccount(ctx, s.db.Pool(), actor, kind, id)
}

type workspaceQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func resolveWorkspaceResourceAccount(ctx context.Context, q workspaceQuerier, actor, kind, id string) (string, error) {
	ws, selected := workspace.FromContext(ctx)
	if !selected {
		return actor, nil
	}
	var query string
	switch kind {
	case "tunnel":
		query = `SELECT account_id FROM paperboat.tunnels WHERE id=$3 AND paperboat.workspace_tunnel_management_allowed($1,$2,id)`
	case "route":
		query = `SELECT t.account_id FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id WHERE r.id=$3 AND paperboat.workspace_tunnel_management_allowed($1,$2,t.id)`
	case "domain_binding":
		query = `SELECT t.account_id FROM paperboat.tunnel_domains d JOIN paperboat.tunnels t ON t.id=d.tunnel_id WHERE d.id=$3 AND paperboat.workspace_tunnel_management_allowed($1,$2,t.id)`
	default:
		return "", ErrNotFound
	}
	var account string
	err := q.QueryRow(ctx, query, actor, nullableText(ws.TeamID), id).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return account, err
}

func (s *Store) authorizeWorkspaceLeaseTx(ctx context.Context, tx *db.Tx, actor, leased string) error {
	ws, selected := workspace.FromContext(ctx)
	if !selected {
		return nil
	}
	if err := workspace.ValidateTx(ctx, tx, actor, ws); workspace.Refused(err) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_tunnel_management_allowed($1,$2,$3)`, actor, nullableText(ws.TeamID), leased).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrNotFound
	}
	return nil
}

// authorizeMachineLeaseTx is authorizeWorkspaceLeaseTx for the machine that runs the tunnel: it asks for no SSO sign-in.
func authorizeMachineLeaseTx(ctx context.Context, tx *db.Tx, account, leased string) error {
	ws, _ := workspace.FromContext(ctx)
	var stands bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_tunnel_stands($1,$2,$3)`, account, nullableText(ws.TeamID), leased).Scan(&stands); err != nil {
		return err
	}
	if !stands {
		return ErrNotFound
	}
	return nil
}

// resolveWorkspaceOperationAccount is the account an operation is kept under, once actor may act on it. An operation of a
// team's tunnel asks for the team's SSO sign-in, whoever made the tunnel.
func resolveWorkspaceOperationAccount(ctx context.Context, tx *db.Tx, actor, operation string) (string, error) {
	var kind, tunnel string
	var resource sql.NullString
	if err := tx.QueryRow(ctx, `SELECT o.resource_kind,o.resource_id,coalesce(CASE o.resource_kind WHEN 'tunnel' THEN o.resource_id
  WHEN 'route' THEN (SELECT r.tunnel_id FROM paperboat.tunnel_routes r WHERE r.id=o.resource_id)
  WHEN 'domain_binding' THEN (SELECT d.tunnel_id FROM paperboat.tunnel_domains d WHERE d.id=o.resource_id) END,'')
 FROM paperboat.operations o WHERE o.id=$1`, operation).Scan(&kind, &resource, &tunnel); err != nil {
		return "", translate(err)
	}
	if err := teams.SSOCheckTunnelTx(ctx, tx, tunnel, actor); err != nil {
		return "", err
	}
	if _, selected := workspace.FromContext(ctx); !selected {
		return actor, nil
	}
	if !resource.Valid {
		return "", ErrNotFound
	}
	return resolveWorkspaceResourceAccount(ctx, tx, actor, kind, resource.String)
}
