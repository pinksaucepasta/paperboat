// Package machineaccess is the one authorization of an account's action on a machine: what the workspace's policy gives
// the account, in the workspace the request selected, held to the API token or recipe the request was made with.
package machineaccess

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// WorkspaceTeam is the workspace the request selected, or the one its credential is pinned to, as the queries take it:
// whether there is one, and its team (NULL for Personal).
func WorkspaceTeam(ctx context.Context) (bool, sql.NullString) {
	scope, ok := workspace.FromContext(ctx)
	if !ok {
		scope, ok = workspace.Pinned(ctx)
	}
	if !ok {
		return false, sql.NullString{}
	}
	teamID := sql.NullString{}
	if scope.TeamID != "" {
		teamID = sql.NullString{String: scope.TeamID, Valid: true}
	}
	return true, teamID
}

// ForCapability is the one machine authorization of terminal, exec, managed SSH and
// files. A request made with an API token is also held to the token's scope (PLAN F18-06).
// sql.ErrNoRows is a machine the account may not use so, teams.ErrSSORequired one it may after its team's SSO sign-in.
func ForCapability(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineForCapabilityParams) (dbsqlc.UserMachine, error) {
	var row dbsqlc.UserMachine
	var err error
	workspaceSet, teamID := WorkspaceTeam(ctx)
	if !workspaceSet {
		row, err = q.GetUserMachineForCapability(ctx, in)
	} else {
		row, err = q.GetUserMachineForCapabilityInWorkspace(ctx, dbsqlc.GetUserMachineForCapabilityInWorkspaceParams{
			ID: in.ID, UserID: in.UserID, Capability: in.Capability, WorkspaceSet: true, WorkspaceTeamID: teamID,
		})
	}
	if err != nil {
		return row, Refusal(ctx, q, in, err)
	}
	if err := HeldToCredential(ctx, q, row.ID, in.Capability); err != nil {
		return dbsqlc.UserMachine{}, err
	}
	return row, nil
}

// Refusal is err of a query that gives in's machine only to an account that may use it so. No row because the team's SSO
// sign-in is due is teams.ErrSSORequired: the person is told to sign in. Any other missing row stays "no such machine".
func Refusal(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineForCapabilityParams, err error) error {
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	workspaceSet, teamID := WorkspaceTeam(ctx)
	decision, reasonErr := q.MachineAccessDecision(ctx, dbsqlc.MachineAccessDecisionParams{Actor: in.UserID, Machine: in.ID, Capability: in.Capability, ScopeSet: workspaceSet, ScopeTeam: teamID})
	if reasonErr != nil {
		return reasonErr
	}
	if decision.Reason == "team_sso_required" {
		return teams.ErrSSORequired
	}
	return err
}

// HeldToCredential refuses a machine action the request's own credential does not cover: an API token's scope or a
// recipe's reach. What the account may do is the caller's separate check.
func HeldToCredential(ctx context.Context, q *dbsqlc.Queries, machineID, capability string) error {
	if token, ok := auth.APITokenFromContext(ctx); ok {
		allowed, err := q.APITokenScopeAllows(ctx, dbsqlc.APITokenScopeAllowsParams{TokenID: token, MachineID: machineID, Capability: capability})
		if err != nil {
			return err
		}
		if !allowed {
			return auth.ErrOutsideTokenScope
		}
	}
	if recipeID, check := auth.RecipeReachCheck(ctx, machineID); check {
		allowed, err := q.RecipeReachAllows(ctx, dbsqlc.RecipeReachAllowsParams{RecipeID: recipeID, MachineID: machineID, Capability: capability})
		if err != nil {
			return err
		}
		if !allowed {
			return auth.ErrOutsideReach
		}
	}
	return nil
}
