package tunnelstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
)

// AccessPeople is the choice of a list of people; the other choices are the access modes.
const AccessPeople = "people"

// AccessRight is what an account may do about who can open a tunnel (accessrights), whether the tunnel is its own on its own
// machine, and the team that owns the tunnel. A tunnel that does not exist gives nothing.
func AccessRight(ctx context.Context, q workspaceQuerier, actor, tunnel string, person bool) (right accessrights.Right, own bool, team string, err error) {
	resource := accessrights.Resource{Kind: "tunnel", ID: tunnel, Action: "tunnel_manage"}
	err = q.QueryRow(ctx, `SELECT account_id,created_by_host_id,coalesce(owner_team_id,'') FROM paperboat.tunnels WHERE id=$1`, tunnel).
		Scan(&resource.Owner, &resource.Machine, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		return right, false, "", nil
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
// Whoever manages a tunnel can close it. On a team's machine it never opens to anyone, and to the team only when that team
// owns it too. On a personal machine only a tunnel on its maker's own machine opens to more.
func AccessChoices(ctx context.Context, q workspaceQuerier, actor, tunnel string, person bool) ([]string, error) {
	right, own, team, err := AccessRight(ctx, q, actor, tunnel, person)
	if err != nil {
		return nil, err
	}
	var choices []string
	for _, choice := range []struct {
		name    string
		allowed bool
	}{
		{"private", right.Team == "" || right.Manages},
		{AccessPeople, right.Change},
		{"team", own || right.Manages && right.Change && right.Team == team},
		{"public", own},
	} {
		if choice.allowed {
			choices = append(choices, choice.name)
		}
	}
	return choices, nil
}
