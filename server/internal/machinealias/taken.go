package machinealias

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ServiceError refuses a machine a name that an app or device of its workspace has: <name>.<domain> is one thing.
type ServiceError struct{ Name string }

func (e *ServiceError) Error() string {
	return "an app or device named " + e.Name + " exists in this workspace; choose another name for the machine, or rename that service first"
}

// Taken is what the database's refusal of a machine's name means (paperboat.keep_machine_name): a ServiceError, or conflict
// when another machine has the name. It is nil for any other error.
func Taken(err, conflict error) error {
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "23505" {
		return nil
	}
	switch refused.ConstraintName {
	case "workspace_names_service":
		return &ServiceError{Name: refused.Detail}
	case "user_machines_owner_alias", "user_machines_active_alias":
		return conflict
	}
	return nil
}
