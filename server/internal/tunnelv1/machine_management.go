package tunnelv1

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// ErrMachinePublicationDenied refuses somebody who may not open a tunnel to more people: it is on another account's machine, or a
// rule denies it there.
var ErrMachinePublicationDenied = tunnelstore.ErrLeasePublicationDenied

type tunnelManagementRepository interface {
	ResolveManagementAccount(context.Context, string, string) (string, bool, error)
}
type tunnelManagementKey struct{}

// tunnelEndKey marks a request that only reads or ends a tunnel: a team's owner and admins may on the team's machines, whatever
// the policy says.
type tunnelEndKey struct{}

func endingTunnel(ctx context.Context) context.Context {
	return context.WithValue(ctx, tunnelEndKey{}, true)
}

// managementRightSQL is the right a request on tunnel t needs; its arguments are the actor, whether a workspace is selected,
// and its team.
func managementRightSQL(ctx context.Context, actor, selected, team string) string {
	if ctx.Value(tunnelEndKey{}) != nil {
		return `paperboat.tunnel_end_allowed(` + actor + `,` + selected + `,` + team + `,t.id)`
	}
	return `paperboat.tunnel_management_allowed(` + actor + `,t.id) AND (NOT ` + selected + ` OR paperboat.workspace_tunnel_management_allowed(` + actor + `,` + team + `,t.id))`
}

type tunnelManagementScope struct{ actor, owner, tunnel, host string }

func (r *SQLRepository) ResolveManagementAccount(ctx context.Context, actor, tunnel string) (string, bool, error) {
	var owner string
	var shared bool
	ws, selected := workspace.FromContext(ctx)
	err := r.db.Pool().QueryRow(ctx, `SELECT t.account_id,NOT(t.account_id=$1 AND m.owner_team_id IS NULL AND m.user_id=$1 OR m.owner_team_id IS NOT NULL AND m.owner_team_id IS NOT DISTINCT FROM t.owner_team_id) FROM paperboat.tunnels t JOIN paperboat.user_machines m ON m.id=t.created_by_host_id WHERE t.id=$2 AND `+managementRightSQL(ctx, `$1::text`, `$3::boolean`, `$4::text`), actor, tunnel, selected, nullableString(ws.TeamID)).Scan(&owner, &shared)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrNotFound
	}
	return owner, shared, err
}

// scopeTunnelManagement finds the account the tunnel is stored under. shared: the actor only manages it, and its address and
// domains are its owner's to choose; a team's tunnel on the team's machine is nobody's in particular.
func scopeTunnelManagement(ctx context.Context, repository tunnelManagementRepository, request tunnelapi.RequestContext, tunnel string) (context.Context, tunnelapi.RequestContext, bool, error) {
	actor := request.Actor.Authority()
	owner, shared, err := repository.ResolveManagementAccount(ctx, actor, tunnel)
	if err != nil {
		return ctx, request, false, err
	}
	// AccountID addresses the persisted resource; ActorID continues to name the
	// authenticated actor for authorization and audit. Neither is a client field.
	request.Actor.AccountID = owner
	return context.WithValue(ctx, tunnelManagementKey{}, tunnelManagementScope{actor: actor, owner: owner, tunnel: tunnel, host: request.Actor.HostID}), request, shared, nil
}

// Twin of tunnelstore authorizeWorkspaceLeaseTx: the tunnel management decisions stay separate (different tables, no divergence); a policy change lands in both.
func authorizeTunnelManagementTx(ctx context.Context, tx *db.Tx) error {
	scope, ok := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope)
	if !ok {
		return nil
	}
	if err := teams.Lock(ctx, tx); err != nil {
		return err
	}
	var allowed bool
	ws, selected := workspace.FromContext(ctx)
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnels t WHERE t.id=$1 AND t.account_id=$2 AND `+managementRightSQL(ctx, `$3::text`, `$4::boolean`, `$5::text`)+` AND ($6='' OR t.created_by_host_id=$6))`, scope.tunnel, scope.owner, scope.actor, selected, nullableString(ws.TeamID), scope.host).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrNotFound
	}
	return nil
}

// authorizePublicTx refuses to start a tunnel that is open to everyone when who asks may not open one there.
func authorizePublicTx(ctx context.Context, tx *db.Tx) error {
	scope, ok := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope)
	if !ok {
		return nil
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT access_mode<>'public' OR tunnel_public_allowed($2,owner_team_id,created_by_host_id) FROM tunnels WHERE id=$1`, scope.tunnel, scope.actor).Scan(&allowed); err != nil {
		return translate(err)
	}
	if !allowed {
		return ErrMachinePublicationDenied
	}
	return nil
}

// onTeamHostTx reports whether the team that owns the tunnel owns its machine too: the tunnel is the team's then, not that of
// the account it is stored under.
func onTeamHostTx(ctx context.Context, tx *db.Tx, tunnel string) (bool, error) {
	var teams bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id AND m.owner_team_id=t.owner_team_id WHERE t.id=$1)`, tunnel).Scan(&teams)
	return teams, translate(err)
}
