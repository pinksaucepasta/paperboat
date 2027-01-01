package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// ErrNoOrigin refuses a session whose maker is not known. It would otherwise be a full login of its account.
var ErrNoOrigin = errors.New("the credential this sign-in comes from is not known")

// Origin is what a new session comes from, and so what it may do and when it ends: a signed-in person, or the API token
// or recipe whose limits it keeps. The zero Origin is unknown and makes no session.
type Origin struct{ kind, id string }

// ByPerson is a person who signed in or approved it themselves: the session is a full login of theirs.
func ByPerson() Origin { return Origin{kind: "person"} }

// ByAPIToken is an API token, directly or through a session of it.
func ByAPIToken(id string) Origin { return Origin{kind: "api_token", id: id} }

// ByRecipe is a recipe, through a session of it.
func ByRecipe(id string) Origin { return Origin{kind: "recipe", id: id} }

// StoredOrigin is the Origin that Columns wrote.
func StoredOrigin(kind, apiToken, recipe sql.NullString) Origin {
	return Origin{kind: kind.String, id: apiToken.String + recipe.String}
}

// Columns are origin as a row stores it, or ErrNoOrigin.
func (o Origin) Columns() (kind, apiToken, recipe sql.NullString, err error) {
	kind = sql.NullString{String: o.kind, Valid: true}
	switch {
	case o.kind == "person" && o.id == "":
	case o.kind == "api_token" && o.id != "":
		apiToken = sql.NullString{String: o.id, Valid: true}
	case o.kind == "recipe" && o.id != "":
		recipe = sql.NullString{String: o.id, Valid: true}
	default:
		return sql.NullString{}, apiToken, recipe, ErrNoOrigin
	}
	return kind, apiToken, recipe, nil
}

// Restricted is whether the server decides every action of the session, by the token's or the recipe's limits.
func (o Origin) Restricted() bool { return o != ByPerson() }

// SessionOriginTx is the origin of account's existing pb session.
func SessionOriginTx(ctx context.Context, tx *db.Tx, account, sessionID string) (Origin, error) {
	var apiToken, recipe sql.NullString
	if err := tx.QueryRow(ctx, `SELECT api_token_id,recipe_id FROM cli_client_sessions WHERE id=$1 AND user_id=$2`, sessionID, account).Scan(&apiToken, &recipe); err != nil {
		return Origin{}, err
	}
	switch {
	case recipe.Valid:
		return ByRecipe(recipe.String), nil
	case apiToken.Valid:
		return ByAPIToken(apiToken.String), nil
	}
	return ByPerson(), nil
}
