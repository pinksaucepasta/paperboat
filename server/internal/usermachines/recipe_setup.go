package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	machineserviceswire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// ErrRecipeUnavailable means the session's recipe was revoked while the machine was pairing.
var ErrRecipeUnavailable = errors.New("recipe revoked")

// RecipeFullError means the recipe already has max_machines machines.
type RecipeFullError struct {
	Name string
	Max  int
}

func (e *RecipeFullError) Error() string { return "recipe " + e.Name + " has reached max_machines" }

// ErrRecipeMachineExists means a recipe session tried to set up a machine other than its own: a recipe
// install only adds new machines, and a session bound to a machine sets up only that machine.
var ErrRecipeMachineExists = errors.New("a recipe session sets up only a new machine or its own")

// refuseRecipeAdoptionTx refuses a recipe session that sets up an existing machine (found by its public
// identity key) unless the session is already bound to that machine (a retry in the same session). The public
// key is not a secret (GET /v1/machines/{id} shows it) and the root check of a recipe install runs only on the
// client, so without this a signed-in user, their unprivileged daemon or any holder of a recipe token could
// make another machine of the account (even one of the same recipe) the machine of their session or recipe.
// The server only limits recipe sessions to new machines (and a bound session to its own); it is not machine
// consent: a removed machine can still be set up again as a new one.
func refuseRecipeAdoptionTx(ctx context.Context, tx *db.Tx, machineID string) error {
	recipeID, ok := auth.RecipeFromContext(ctx)
	if !ok {
		return nil
	}
	if auth.RecipeSessionMachine(ctx) != machineID {
		return ErrRecipeMachineExists
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM recipe_machines WHERE machine_id=$1 AND recipe_id=$2)`, machineID, recipeID).Scan(&own); err != nil {
		return err
	}
	if !own {
		return ErrRecipeMachineExists
	}
	return nil
}

// ErrRecipeSessionUsed means a recipe session that already set up a machine tried to set up another one.
var ErrRecipeSessionUsed = errors.New("this recipe session already set up another machine")

// refuseRecipeNewMachineTx refuses a recipe session already bound to a machine that sets up a new one: a
// session sets up only its own machine; another machine starts its own session from the recipe token.
func refuseRecipeNewMachineTx(ctx context.Context) error {
	if _, ok := auth.RecipeFromContext(ctx); ok && auth.RecipeSessionMachine(ctx) != "" {
		return ErrRecipeSessionUsed
	}
	return nil
}

// attachRecipeMachineTx makes a machine set up by a recipe session the recipe's (PLAN F26 section
// 6), in the setup transaction: counted against max_machines, shared into a team recipe's team,
// tagged with the recipe's tags, given its machine_lifetime deadline, bound to the session so
// the reach never limits the machine's own pb, with the recipe's services published and its exit node offered.
func attachRecipeMachineTx(ctx context.Context, tx *db.Tx, account, machineID, session string) error {
	recipeID, ok := auth.RecipeFromContext(ctx)
	if !ok {
		return nil
	}
	var teamID, name string
	var canonical []byte
	var max, machines int
	err := tx.QueryRow(ctx, `SELECT coalesce(r.team_id,''), r.name, r.canonical, coalesce(r.max_machines,0),
	 (SELECT count(*) FROM recipe_machines rm JOIN live_user_machines m ON m.id=rm.machine_id WHERE rm.recipe_id=r.id AND rm.machine_id<>$3)
	 FROM recipes r WHERE r.id=$1 AND r.account_id=$2 AND r.revoked_at IS NULL FOR UPDATE`, recipeID, account, machineID).Scan(&teamID, &name, &canonical, &max, &machines)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRecipeUnavailable
	}
	if err != nil {
		return err
	}
	if max > 0 && machines >= max {
		return &RecipeFullError{Name: name, Max: max}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO recipe_machines(machine_id,recipe_id,remove_at)
	 SELECT $1, r.id, now() + r.machine_lifetime FROM recipes r WHERE r.id=$2 ON CONFLICT (machine_id) DO NOTHING`, machineID, recipeID); err != nil {
		return err
	}
	if session != "" {
		// The session must end up bound to exactly this machine: a session bound to another one is refused.
		bound, err := tx.Queries().BindCLIClientSessionToUserMachine(ctx, dbsqlc.BindCLIClientSessionToUserMachineParams{TargetMachineID: sql.NullString{String: machineID, Valid: true}, TargetCLISessionID: session, TargetUserID: account})
		if err != nil {
			return err
		}
		if bound != 1 {
			return ErrRecipeSessionUsed
		}
	}
	w := teams.Workspace{Owner: account}
	if teamID != "" {
		if _, err := teams.ShareEnrolledMachineTx(ctx, tx, account, teamID, machineID); err != nil {
			return err
		}
		w = teams.Workspace{TeamID: teamID}
	}
	var stored struct {
		Tags     []string        `json:"tags"`
		Services []recipeService `json:"services"`
		ExitNode bool            `json:"exit_node"`
	}
	if err := json.Unmarshal(canonical, &stored); err != nil {
		return err
	}
	if err := teams.SetRecipeMachineTagsTx(ctx, tx, w, account, name, machineID, stored.Tags); err != nil {
		return err
	}
	return applyRecipeServicesTx(ctx, tx, account, machineID, stored.Services, stored.ExitNode)
}

// recipeService is a canonical recipe services entry (shared/recipe.Service: name filled in, ports canonical).
type recipeService struct {
	Target string `json:"target"`
	Name   string `json:"name"`
	Ports  string `json:"ports"`
}

// applyRecipeServicesTx publishes a recipe's services from the new machine, its owner as the publisher, through the
// same statement as pb service publish (a retried setup keeps what it published), offers the machine as an exit
// node, and tells every daemon that lists the machine (and the machine itself, to check its host services' ports).
// shortcut: no workspace service cap here (a recipe adds at most 16 per machine); check it if recipes grow.
func applyRecipeServicesTx(ctx context.Context, tx *db.Tx, account, machineID string, services []recipeService, exitNode bool) error {
	if len(services) == 0 && !exitNode {
		return nil
	}
	hosts := false
	for _, svc := range services {
		kind, port, target, err := machineserviceswire.ParseTarget(svc.Target)
		if err != nil {
			return err
		}
		in, err := machineserviceswire.ValidateServicePublish(machineserviceswire.ServicePublish{MachineID: machineID, Name: svc.Name, Kind: kind, Port: port, Target: target, Ports: svc.Ports})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, machineservices.InsertServiceSQL+` ON CONFLICT DO NOTHING`, machineservices.InsertServiceArgs(account, in)...); err != nil {
			return err
		}
		hosts = hosts || kind == machineserviceswire.KindHost
	}
	if exitNode {
		if _, err := tx.Exec(ctx, `UPDATE user_machines SET exit_node_offered=true WHERE id=$1`, machineID); err != nil {
			return err
		}
	}
	if hosts {
		if _, err := tx.Exec(ctx, `SELECT publish_machine_topic(ARRAY[$1::text],'lan_requests')`, machineID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `SELECT publish_account_topic(machine_audience_accounts($1),'machine_services')`, machineID)
	return err
}
