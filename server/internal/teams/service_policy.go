package teams

import (
	"context"
	"database/sql"
)

// rowQuerier is a database or transaction (database/sql).
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ServiceReachAllowed reports whether viewer may reach the published service on at least one port, under the personal
// workspace of its machine's owner or a team the machine is shared with: its publisher (host and subnet services) or a
// service: rule. For a port service it answers only for service: rules; the machine's own private_access is separate.
// A grant checks the exact port again (nativeprivateaccess).
func ServiceReachAllowed(ctx context.Context, q rowQuerier, viewer, service string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.id=$2 AND (paperboat.service_reach_allowed($1,NULL,n.id,NULL)
	 OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=n.machine_id AND b.active
	  AND paperboat.service_reach_allowed($1,b.team_id,n.id,NULL))))`, viewer, service).Scan(&ok)
	return ok, err
}

// ExitNodeAllowed reports whether viewer may use machine as an exit node now: the machine offers it, and the viewer is
// its personal owner or an exit_node rule of a team it is shared with allows them.
func ExitNodeAllowed(ctx context.Context, q rowQuerier, viewer, machine string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_exit_authorities($1,$2))`, viewer, machine).Scan(&ok)
	return ok, err
}

// PublishServiceDenied reports whether a deny in machine's home policy takes publish_service from actor. Whether the
// actor manages the machine at all is paperboat.machine_management_allowed's.
func PublishServiceDenied(ctx context.Context, q rowQuerier, actor, machine string) (bool, error) {
	var denied bool
	err := q.QueryRowContext(ctx, `SELECT paperboat.machine_publish_service_denied($1,$2)`, actor, machine).Scan(&denied)
	return denied, err
}
