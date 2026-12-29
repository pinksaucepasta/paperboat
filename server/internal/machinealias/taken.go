package machinealias

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// What has a name (TakenError.By).
const (
	Machine = "machine"
	Service = "service"
)

// TakenError refuses a machine a name that its workspace has given away: <name>.<domain> is one machine, app or device.
type TakenError struct {
	Name string
	// By is Machine or Service, and "" when the person may not know which.
	By       string
	Conflict error // the package's own error for it
	// Workspace is where the name is taken: an account, or 'team:' and the team; "" for the workspace the machine is in.
	Workspace string
	// Moving is a machine that brings its name along to another workspace.
	Moving bool
}

func (e *TakenError) Unwrap() error { return e.Conflict }

func (e *TakenError) Error() string {
	next, where := " Choose another name.", "in this workspace"
	if e.Moving {
		next, where = " Rename this machine first.", "there"
	}
	if e.By == "" {
		return "This name is already used " + where + "." + next
	}
	return "A " + e.By + " named " + e.Name + " already exists." + next
}

// Taken is what the database's refusal of a machine's name means (paperboat.keep_machine_name): a TakenError that does not say
// what has the name (Describe does), or nil for any other error.
func Taken(err, conflict error, name string) *TakenError {
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23505" {
		return nil
	}
	switch refused.ConstraintName {
	case "user_machines_owner_alias", "user_machines_active_alias":
		return &TakenError{Name: name, Conflict: conflict}
	}
	return nil
}

// holder is what has the name $4 ("" for the one machine $2 has) in a workspace ($3: the account, or 'team:' and the team; "" for the one of machine $2), when
// $1, with the scoped API token $5 if it is one, sees it in its lists: everything in Personal and for a team's owner and
// admins; else a machine they manage or reach, and a service of a machine they manage or one they reach.
const holder = `SELECT CASE WHEN n.machine_id IS NULL THEN 'service' ELSE 'machine' END,n.name
FROM paperboat.workspace_names n
LEFT JOIN paperboat.machine_port_names s ON s.id=n.service_id
LEFT JOIN paperboat.teams t ON 'team:'||t.team_id=n.workspace
LEFT JOIN paperboat.team_members a ON a.team_id=t.team_id AND a.account_id=$1 AND a.active
WHERE n.name=coalesce(nullif(lower($4),''),(SELECT lower(m.alias) FROM paperboat.user_machines m WHERE m.id=$2)) AND n.workspace=coalesce(nullif($3,''),(SELECT CASE WHEN m.owner_team_id IS NULL THEN m.user_id ELSE 'team:'||m.owner_team_id END FROM paperboat.user_machines m WHERE m.id=$2))
 AND ($5::text IS NULL OR paperboat.api_token_scope_sees($5,coalesce(n.machine_id,s.machine_id),NULL))
 AND (n.workspace=$1 OR a.account_id IS NOT NULL AND (t.owner_account=$1 OR a.role='admin' OR paperboat.machine_management_allowed($1,coalesce(n.machine_id,s.machine_id))
  OR CASE WHEN n.machine_id IS NULL THEN paperboat.viewer_reaches_service($1,s.id) ELSE paperboat.team_machine_reached($1,t.team_id,n.machine_id)
   OR paperboat.team_machine_bound_for($1,t.team_id,n.machine_id) AND EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage']) cap
    WHERE NOT isempty(paperboat.workspace_policy_rule_ports($1,t.team_id,n.machine_id,cap))) END))`

// Describe adds to a TakenError in err what has the name, if actor may see it. machine is the one to be named. token is auth.ScopedToken.
// It is called after the refused transaction has ended.
func Describe(ctx context.Context, db *sql.DB, actor, machine string, token sql.NullString, err error) error {
	var taken *TakenError
	if !errors.As(err, &taken) || taken.By != "" {
		return err
	}
	told := *taken
	switch failed := db.QueryRowContext(ctx, holder, actor, machine, taken.Workspace, taken.Name, token).Scan(&told.By, &told.Name); {
	case errors.Is(failed, sql.ErrNoRows): // hidden from them, or free again
		return err
	case failed != nil:
		return failed
	}
	return &told
}
