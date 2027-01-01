// Package accessrights decides who may change who can use something on a machine: a tunnel's people and access keys, and
// every other resource with a "Who can access" setting. It is the only place that decides it.
package accessrights

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// ErrNoRight answers a question that cannot be decided: nobody has a right to a resource that names no machine or maker, or
// of a kind that is not known here.
var ErrNoRight = errors.New("nobody may change this resource's access")

// actions are the kinds decided here, with the machine capability that manages each.
var actions = map[string]string{"tunnel": "tunnel_manage"}

// Resource is what the setting belongs to.
type Resource struct {
	Kind    string // as teams share it (team_resource_bindings.resource_kind)
	ID      string
	Owner   string // the account it is stored under: on a personal machine the one that made it
	Machine string // the machine it is on
	Action  string // the machine capability that manages this kind there (actions)
}

// Right is what one account may do about a resource's access.
type Right struct {
	// Change: it may change who can use it. See: it may read who can, and take a single access key away.
	Change, See bool
	// Team owns the machine; empty for a personal one, which MachineOwner owns.
	Team, MachineOwner string
	// Manages: on a team's machine, the team's policy lets it manage this kind of thing there.
	Manages bool
	// AdminTeam is the team it is shared with whose owner or admin the account is, when the right rests on that alone. A
	// request on it needs that team's SSO sign-in, as the team's other settings do; Manages already includes that.
	AdminTeam string
}

// Of is actor's right, on current facts when q is the transaction that makes the change.
//
// On a team's machine the right to manage that kind of thing there decides, the same decision that lets somebody edit or
// stop it; having made it counts for nothing, and who added the machine even less. A person has to change it there (Person): without one, somebody who manages
// it still sees their own. On a personal machine it is its maker's alone. On both, an owner or admin of a team it is shared
// with has the right too, whatever the policy says.
func Of(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, actor string, r Resource, person bool) (Right, error) {
	if actor == "" || r.ID == "" || r.Owner == "" || r.Machine == "" || r.Action == "" || actions[r.Kind] != r.Action {
		return Right{}, ErrNoRight
	}
	var right Right
	var active, manages, made bool
	var adminTeam string
	err := q.QueryRow(ctx, `SELECT coalesce(m.owner_team_id,''), m.user_id,
 EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=$1 AND u.status='active') AND (m.owner_team_id IS NOT NULL OR EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=$2 AND u.status='active')),
 -- A tunnel has its own management decision, which asks the same policy action.
 coalesce(CASE WHEN m.owner_team_id IS NULL THEN false WHEN $3::text='tunnel' THEN paperboat.tunnel_management_allowed($1,$4)
  ELSE paperboat.machine_capability_allowed($1,m.id,$6::text) END,false),
 coalesce((SELECT t.team_id FROM paperboat.team_resource_bindings b JOIN paperboat.teams t ON t.team_id=b.team_id
  LEFT JOIN paperboat.team_members p ON p.team_id=t.team_id AND p.account_id=$1 AND p.active
  WHERE b.resource_kind=$3 AND b.resource_id=$4 AND b.owner_account=$2 AND b.active AND t.deleted_at IS NULL AND NOT t.suspended
   AND paperboat.team_role_allows(CASE WHEN t.owner_account=$1 THEN 'owner' ELSE p.role END,'settings.manage')
  ORDER BY paperboat.team_member_sso_ok(t.team_id,$1) DESC,t.team_id LIMIT 1),''),
 CASE WHEN m.owner_team_id IS NOT NULL AND $3::text='tunnel' THEN coalesce(paperboat.tunnel_maker($4)=$1,false) ELSE $1::text=$2::text END
FROM paperboat.user_machines m WHERE m.id=$5`, actor, r.Owner, r.Kind, r.ID, r.Machine, r.Action).
		Scan(&right.Team, &right.MachineOwner, &active, &manages, &adminTeam, &made)
	if errors.Is(err, pgx.ErrNoRows) {
		return Right{}, ErrNoRight
	}
	if err != nil {
		return Right{}, err
	}
	admin := adminTeam != ""
	if right.Team == "" {
		if actor != r.Owner {
			right.AdminTeam = adminTeam
		}
		right.Change = active && (actor == r.Owner || admin)
		right.See = right.Change
		return right, nil
	}
	right.Manages = manages
	if !manages || !person && !made {
		right.AdminTeam = adminTeam
	}
	right.Change = person && active && (manages || admin)
	right.See = right.Change || active && (admin || manages && made)
	return right, nil
}

// Person reports that no API token made the request, nor a session made from one.
func Person(ctx context.Context) bool {
	_, token := auth.APITokenFromContext(ctx)
	return !token
}
