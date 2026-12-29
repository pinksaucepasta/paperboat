package tunnelstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// AccessPeople is the choice of a list of people; the other choices are the access modes.
const AccessPeople = "people"

// AccessRight is what an account may do about who can open a tunnel (accessrights), whether the tunnel is its own on its own
// machine, and the team that owns the tunnel. A tunnel that does not exist is
// accessrights.ErrNoRight.
func AccessRight(ctx context.Context, q workspaceQuerier, actor, tunnel string, person bool) (right accessrights.Right, own bool, team string, err error) {
	resource := accessrights.Resource{Kind: "tunnel", ID: tunnel, Action: "tunnel_manage"}
	err = q.QueryRow(ctx, `SELECT account_id,created_by_host_id,coalesce(owner_team_id,'') FROM paperboat.tunnels WHERE id=$1`, tunnel).
		Scan(&resource.Owner, &resource.Machine, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		return right, false, "", accessrights.ErrNoRight
	}
	if err != nil {
		return right, false, "", err
	}
	right, err = accessrights.Of(ctx, q, actor, resource, person)
	return right, right.Team == "" && actor == resource.Owner && actor == right.MachineOwner, team, err
}

// AccessChoices is what an account may change who can open a tunnel to: the access modes and AccessPeople, which also
// covers the access keys. A change asks this inside its transaction, and a read shows the same.
//
// Whoever manages a tunnel can close it. On a team's machine it opens to the team when that team owns it too, and to anyone
// unless a rule denies it. On a personal machine only a tunnel on its maker's own machine opens to more. notTeam is why "team"
// is left out for somebody who has the right to it (teamRefusal).
func AccessChoices(ctx context.Context, q workspaceQuerier, actor, tunnel string, person bool) (choices []string, notTeam, err error) {
	right, own, team, err := AccessRight(ctx, q, actor, tunnel, person)
	if errors.Is(err, accessrights.ErrNoRight) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	toTeam := own || right.Manages && right.Change && right.Team == team
	public := toTeam
	if public {
		if err := q.QueryRow(ctx, `SELECT paperboat.tunnel_public_allowed($1,t.owner_team_id,t.created_by_host_id) FROM paperboat.tunnels t WHERE t.id=$2`, actor, tunnel).Scan(&public); err != nil {
			return nil, nil, err
		}
	}
	if toTeam && team != "" {
		if notTeam, err = teamRefusal(ctx, q, actor, team); err != nil {
			return nil, nil, err
		}
	}
	for _, choice := range []struct {
		name    string
		allowed bool
	}{
		{"private", right.Team == "" || right.Manages},
		{AccessPeople, right.Change},
		{"team", toTeam && notTeam == nil},
		{"public", public},
	} {
		if choice.allowed {
			choices = append(choices, choice.name)
		}
	}
	return choices, notTeam, nil
}

// teamRefusal is why actor cannot open a tunnel to the team that owns it: they are not in it, their single sign-on there is
// due, or it does not pay.
func teamRefusal(ctx context.Context, q workspaceQuerier, actor, team string) (refusal, err error) {
	var member, signedOn, paid bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=$2 AND m.active
 JOIN paperboat.users u ON u.id=m.account_id AND u.status='active' WHERE t.team_id=$1 AND t.deleted_at IS NULL AND NOT t.suspended),
 paperboat.team_member_sso_ok($1,$2), paperboat.team_paid_entitled($1)`, team, actor).Scan(&member, &signedOn, &paid); err != nil {
		return nil, err
	}
	switch {
	case !member:
		return workspace.ErrForbidden, nil
	case !signedOn:
		return workspace.ErrSSORequired, nil
	case !paid:
		return ErrTeamSubscriptionRequired, nil
	}
	return nil, nil
}
