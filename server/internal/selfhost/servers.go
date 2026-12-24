package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
)

// A server is one machine a workspace added to one of its regions, or an admin for everyone (scope global) (selfhost_servers). It is always paired for both roles, each an
// installation with its own node; runs_tunnels and runs_relay say which of them pbh runs.

var (
	ErrServerNotFound = errors.New("server not found")
	ErrServerExists   = errors.New("a server with that ID already exists")
)

const serverNameMax = 80

// ServerRole is one of the two things a server can run.
type ServerRole struct {
	// On is what the owner chose; it can still run for an account it is shared with. A role that was turned off keeps running until Until, while its work moves away.
	On    bool       `json:"on"`
	Ready bool       `json:"ready"`
	Until *time.Time `json:"until,omitempty"`
}

// Server is one server as the console lists it.
type Server struct {
	ServerID  string    `json:"server_id"` // never changes
	ID        string    `json:"id"`        // the ID its owner typed
	Name      string    `json:"name"`
	Region    string    `json:"region"`
	Address   string    `json:"address"`
	CreatedAt time.Time `json:"created_at"`
	// Paired is false when adding it stopped half way.
	Paired  bool       `json:"paired"`
	Tunnels ServerRole `json:"tunnels"`
	Relay   ServerRole `json:"relay"`
	// LastSeenAt is when either role last reported in; absent before the first report.
	LastSeenAt      *time.Time    `json:"last_seen_at,omitempty"`
	Version         string        `json:"version,omitempty"`
	UpdateAvailable string        `json:"update_available,omitempty"`
	UpdateRequired  string        `json:"update_required,omitempty"`
	Update          *UpdateStatus `json:"update,omitempty"`
	Ports           ServerPorts   `json:"ports"`
	// NodeIDs are its nodes in the admin panel; only on a node for everyone.
	NodeIDs []string `json:"node_ids,omitempty"`
}

// roleUntilSQL is when a drained node leaves service, NULL otherwise.
const roleUntilSQL = `CASE WHEN n.state IN ('draining','offline') AND n.drain_deadline>now() THEN n.drain_deadline END`

const serversSQL = `SELECT v.server_id,v.slug,v.name,v.region,v.address,v.created_at,v.runs_tunnels,v.runs_relay,` + serverRunsTunnelsSQL + `,` + serverRunsRelaySQL + `,
 v.ports,v.ports_firewall,v.ports_checked_at,v.ports_requested_at IS NOT NULL,
 coalesce(bool_and(i.claim_complete),false),
 coalesce(bool_or(` + installationReadySQL + `) FILTER (WHERE i.capability='tunnel'),false),coalesce(bool_or(` + installationReadySQL + `) FILTER (WHERE i.capability='relay'),false),
 max(` + roleUntilSQL + `) FILTER (WHERE i.capability='tunnel'),max(` + roleUntilSQL + `) FILTER (WHERE i.capability='relay'),
 max(n.last_heartbeat_at),
 coalesce((array_agg(c.version ORDER BY n.last_heartbeat_at DESC NULLS LAST) FILTER (WHERE c.version<>''))[1],''),
 CASE WHEN v.scope_kind='global' THEN to_jsonb(array_remove(array_agg(i.node_id ORDER BY i.capability DESC),NULL)) END,
 (SELECT to_jsonb(u) FROM paperboat.selfhost_update_requests u WHERE u.node_id=ANY(array_agg(i.node_id)) ORDER BY u.updated_at DESC LIMIT 1)
 FROM paperboat.selfhost_servers v
 LEFT JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active'
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE v.scope_kind=$1 AND v.scope_id=$2 AND ($3='' OR v.server_id=$3)
 GROUP BY v.server_id ORDER BY lower(v.name),v.server_id`

// ListServers reads the scope's servers by name (a scope holds at most 256 installations, two a server).
func (s *Service) ListServers(ctx context.Context, actor string, scope Scope, operator bool) ([]Server, error) {
	scope, err := s.nodeScope(ctx, actor, scope, false, operator)
	if err != nil {
		return nil, err
	}
	return s.readServers(ctx, scope, "")
}

// GetServer reads one server of whoever may see it.
func (s *Service) GetServer(ctx context.Context, actor, id string, operator bool) (Server, error) {
	scope, err := s.serverScope(ctx, actor, id, false, operator)
	if err != nil {
		return Server{}, err
	}
	list, err := s.readServers(ctx, scope, id)
	if err == nil && len(list) == 0 {
		err = ErrServerNotFound
	}
	if err != nil {
		return Server{}, err
	}
	return list[0], nil
}

func (s *Service) readServers(ctx context.Context, scope Scope, id string) (out []Server, returnErr error) {
	rows, err := s.database.SQL().QueryContext(ctx, serversSQL, scope.Kind, scope.ID, id)
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = withDatabaseCleanupFailure("list_servers", returnErr, rows.Close()) }()
	out = []Server{}
	for rows.Next() {
		var v Server
		var ports, nodes, update []byte
		var checked sql.NullTime
		var checking, runsTunnels, runsRelay bool
		var firewall string
		if err = rows.Scan(&v.ServerID, &v.ID, &v.Name, &v.Region, &v.Address, &v.CreatedAt, &v.Tunnels.On, &v.Relay.On, &runsTunnels, &runsRelay, &ports, &firewall, &checked, &checking,
			&v.Paired, &v.Tunnels.Ready, &v.Relay.Ready, &v.Tunnels.Until, &v.Relay.Until, &v.LastSeenAt, &v.Version, &nodes, &update); err != nil {
			return nil, err
		}
		seen := map[string]string{}
		if err = json.Unmarshal(ports, &seen); err != nil {
			return nil, err
		}
		v.Ports = serverPorts(runsTunnels, runsRelay, seen, firewall)
		v.Ports.Checking = checking
		if checked.Valid {
			v.Ports.CheckedAt = &checked.Time
		}
		if len(nodes) != 0 {
			if err = json.Unmarshal(nodes, &v.NodeIDs); err != nil {
				return nil, err
			}
		}
		if len(update) != 0 {
			if err = json.Unmarshal(update, &v.Update); err != nil {
				return nil, err
			}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// serverScope authorizes actor for the workspace of server id. A server that does not exist and one of another workspace answer alike.
func (s *Service) serverScope(ctx context.Context, actor, id string, write, operator bool) (Scope, error) {
	var scope Scope
	if !s.available() || actor == "" {
		return scope, ErrUnauthorized
	}
	err := s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id FROM paperboat.selfhost_servers WHERE server_id=$1`, id).Scan(&scope.Kind, &scope.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, ErrServerNotFound
	}
	if err != nil {
		return scope, err
	}
	if err = s.seeScope(ctx, actor, scope, operator); err == nil && write {
		_, err = s.authorizeScope(ctx, actor, scope, true, operator)
	}
	return scope, err
}

// ServerChange is what an owner changes on a server; a nil field stays.
type ServerChange struct {
	ID      *string `json:"id"`
	Name    *string `json:"name"`
	Tunnels *bool   `json:"tunnels"`
	Relay   *bool   `json:"relay"`
}

// validServerLabels checks a server's ID and name, as they are typed.
func validServerLabels(id, name string) error {
	if !regionIDPattern.MatchString(id) {
		return invalidRegion("The ID takes lowercase letters, digits and dashes, at most %d. It starts with a letter and does not end with a dash.", regionSlugMax)
	}
	if !validLabel(name, serverNameMax) {
		return invalidRegion("Name the server with 1 to %d characters.", serverNameMax)
	}
	return nil
}

func serverExists(id string) error {
	return &regionError{message: fmt.Sprintf("The ID %q is taken by another server. Choose another.", id), base: ErrServerExists}
}

// serverConflict maps the unique index on a workspace's server IDs to its sentence.
func serverConflict(err error, id string) error {
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "23505" && refused.ConstraintName == "selfhost_servers_scope_kind_scope_id_slug_key" {
		return serverExists(id)
	}
	return err
}

// ChangeServer renames a server or changes what it runs.
func (s *Service) ChangeServer(ctx context.Context, actor, id string, change ServerChange, operator bool) (Server, error) {
	now, err := s.GetServer(ctx, actor, id, operator)
	if err != nil {
		return Server{}, err
	}
	scope, err := s.serverScope(ctx, actor, id, true, operator)
	if err != nil {
		return Server{}, err
	}
	if change.ID != nil || change.Name != nil {
		slug, name := now.ID, now.Name
		if change.ID != nil {
			slug = *change.ID
		}
		if change.Name != nil {
			name = *change.Name
		}
		if err = validServerLabels(slug, name); err != nil {
			return Server{}, err
		}
		err = s.withRegionTx(ctx, actor, scope, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_servers SET slug=$2,name=$3 WHERE server_id=$1`, id, slug, name); err != nil {
				return serverConflict(err, slug)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_installations SET name=$2 WHERE server_id=$1`, id, name); err != nil || !operator {
				return err
			}
			return audit.WriteSQLTx(ctx, tx, changedNode(actor, now, audit.Change{Field: "id", Before: now.ID, After: slug}, audit.Change{Field: "name", Before: now.Name, After: name}))
		})
		if err != nil {
			return Server{}, err
		}
	}
	if change.Tunnels != nil && *change.Tunnels != now.Tunnels.On {
		if err = s.setRole(ctx, actor, scope, now, "tunnel", *change.Tunnels); err != nil {
			return Server{}, err
		}
	}
	if change.Relay != nil && *change.Relay != now.Relay.On {
		if err = s.setRole(ctx, actor, scope, now, "relay", *change.Relay); err != nil {
			return Server{}, err
		}
	}
	return s.GetServer(ctx, actor, id, operator)
}

// changedNode is the event of an admin's change to a node for everyone.
func changedNode(actor string, v Server, changes ...audit.Change) audit.Event {
	return audit.Event{ActorUserID: actor, ActorType: audit.ActorAdmin, EventType: "server.changed", ResourceType: "selfhost_installation", ResourceID: v.ServerID, TargetName: v.Name, Changes: audit.Changed(changes...)}
}

// setRole turns one role of a server on or off for its owner. Off drains its node and moves its work to the workspace's other servers, and
// pbh stops the role once the drain's deadline has passed (ServerRun); while an account it is shared with needs the role, only the
// owner's work leaves (settleRole). On takes it back into service. The ports are checked again for what runs now.
func (s *Service) setRole(ctx context.Context, actor string, scope Scope, of Server, capability string, on bool) error {
	var installation string
	server, operator := of.ServerID, scope.Kind == "global"
	err := s.database.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability=$2 AND state='active'`, server, capability).Scan(&installation)
	if errors.Is(err, sql.ErrNoRows) {
		if of.Paired {
			return &regionError{message: "This node was installed without that role. Remove it, then add it again.", base: ErrInvalid}
		}
		return ErrServerNotFound
	}
	if err != nil {
		return err
	}
	store := `UPDATE paperboat.selfhost_servers SET runs_tunnels=$2,ports_requested_at=now() WHERE server_id=$1`
	if capability == "relay" {
		store = `UPDATE paperboat.selfhost_servers SET runs_relay=$2,ports_requested_at=now() WHERE server_id=$1`
	}
	var drained []string
	_, err = s.changeNodeState(ctx, actor, installation, operator, func(ctx context.Context, tx *db.Tx, id string) error {
		drained = nil // the transaction may be replayed
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if operator && !on && capability == "tunnel" {
			if err := nodedrain.RefuseLastServingEdge(ctx, tx, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, store, server, on); err != nil { // also locks the server
			return err
		}
		if operator {
			// The panel's other buttons for this node were drawn before this change.
			if _, err := tx.Exec(ctx, `UPDATE paperboat.control_tunnel_nodes SET operator_revision=operator_revision+1 WHERE id=$1`, id); err != nil {
				return err
			}
			if err := audit.NewWriter(s.database).WriteTx(ctx, tx, changedNode(actor, of, audit.Change{Field: capability, Before: !on, After: on})); err != nil {
				return err
			}
		}
		node, err := settleRole(ctx, tx, server, capability, scope, on)
		if node != "" {
			drained = append(drained, node)
		}
		return err
	})
	if err != nil {
		return portTaken(err)
	}
	s.afterRoleChange(ctx, scope, drained...)
	return nil
}

// RemoveServer removes a server and both its roles from its workspace.
func (s *Service) RemoveServer(ctx context.Context, actor, id string, operator bool) (returnErr error) {
	scope, err := s.serverScope(ctx, actor, id, true, operator)
	if err != nil {
		return err
	}
	tx, err := s.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { returnErr = withTransactionRollbackFailure("remove_server", returnErr, tx.Rollback()) }()
	if err = lockTeamWrite(ctx, tx, actor, scope); err != nil {
		return err
	}
	if err = lockScope(ctx, tx, scope); err != nil {
		return err
	}
	var raw []byte
	if err = tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(id ORDER BY id),'[]') FROM paperboat.selfhost_installations WHERE server_id=$1 AND state='active'`, id).Scan(&raw); err != nil {
		return err
	}
	var installations []string
	if err = json.Unmarshal(raw, &installations); err != nil {
		return err
	}
	if operator {
		if err = refuseLastServing(ctx, tx, id); err != nil {
			return err
		}
	}
	for _, installation := range installations {
		if err = removeTx(ctx, tx, installation, actor, scope); err != nil {
			return err
		}
	}
	// It ends for everyone it was shared with too: each gets a notice, and nothing of theirs stays on it.
	if _, err = tx.ExecContext(ctx, `SELECT paperboat.selfhost_end_shares_v1($1,make_interval(secs=>$2::float8))`, id, relaylimits.PoolHandoverGrace.Seconds()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, id); err != nil {
		return err
	}
	return portTaken(tx.Commit())
}

// refuseLastServing is nodedrain.RefuseLastServingEdge for a server that is about to go.
func refuseLastServing(ctx context.Context, tx *sql.Tx, server string) error {
	var node string
	var last bool
	// The installation is locked before the region, as setRole does.
	err := tx.QueryRowContext(ctx, `SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel' AND state='active' FOR UPDATE`, server).Scan(&node)
	if err == nil {
		err = tx.QueryRowContext(ctx, nodedrain.LastServingSQL, node).Scan(&last)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no edge, or one that was never added completely
	}
	if err == nil && last {
		err = nodedrain.ErrLastServingEdge
	}
	return err
}

// UpdateServer asks pbh on the server to update to target at its next check-in.
func (s *Service) UpdateServer(ctx context.Context, actor, id, target string, operator bool) (Server, error) {
	if _, err := s.serverScope(ctx, actor, id, true, operator); err != nil {
		return Server{}, err
	}
	// pbh checks in as its tunnel node when it has one (containers.OpenUpdateNode).
	var installation string
	err := s.database.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.selfhost_installations WHERE server_id=$1 AND state='active' ORDER BY capability DESC LIMIT 1`, id).Scan(&installation)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, err
	}
	if _, err = s.RequestUpdate(ctx, actor, installation, operator, target); err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, actor, id, operator)
}

// ServerRun is what pbh is to run on a server now, and whether it still has to do its part of a port check.
type ServerRun struct {
	Tunnels    bool `json:"tunnels"`
	Relay      bool `json:"relay"`
	CheckPorts bool `json:"check_ports"`
}

// serverRun reads what the server that node belongs to runs: a role that was turned off runs until its drain ends. nil: the node has
// no server. The ports are checked once the roles are up, or after three minutes without.
func (s *Service) serverRun(ctx context.Context, node string) (*ServerRun, error) {
	var run ServerRun
	err := s.database.SQL().QueryRowContext(ctx, `SELECT `+serverRunsTunnelsSQL+` OR coalesce(bool_or(i.capability='tunnel' AND n.drain_deadline>now()),false),
 `+serverRunsRelaySQL+` OR coalesce(bool_or(i.capability='relay' AND n.drain_deadline>now()),false),
 v.ports_requested_at IS NOT NULL AND (v.ports_requested_at<now()-interval '3 minutes'
  OR coalesce(bool_and(NOT CASE i.capability WHEN 'tunnel' THEN `+serverRunsTunnelsSQL+` ELSE `+serverRunsRelaySQL+` END
   OR (`+nodeLiveSQL+`) IS TRUE AND (i.capability='relay' OR n.public_ingress_verified_at IS NOT NULL)),false))
 FROM paperboat.selfhost_servers v JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active'
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE v.server_id=(SELECT server_id FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active' LIMIT 1) GROUP BY v.server_id`, node).Scan(&run.Tunnels, &run.Relay, &run.CheckPorts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &run, err
}

// ServerPorts is what a server's firewall must let in for what it runs, with what the last check from outside saw.
type ServerPorts struct {
	Rules     []ServerPort `json:"rules"`
	CheckedAt *time.Time   `json:"checked_at,omitempty"`
	// Checking: pbh has not done its part of the check that was asked for yet.
	Checking bool `json:"checking"`
	// Firewall names the server's own firewall when that is what keeps closed ports closed; empty: they are closed in front of the server.
	Firewall string `json:"firewall,omitempty"`
}

// ServerPort is one rule and its state: open, closed, or empty while nobody looked.
type ServerPort struct {
	edgeports.PortUse
	State string `json:"state,omitempty"`
}

func serverPorts(tunnels, relay bool, seen map[string]string, firewall string) ServerPorts {
	out := ServerPorts{Rules: []ServerPort{}}
	closed := false
	for _, use := range edgeports.ServerPorts(tunnels, relay) {
		port := ServerPort{PortUse: use, State: seen[use.Protocol+"/"+use.Ports]}
		closed = closed || port.State == portClosed
		out.Rules = append(out.Rules, port)
	}
	if closed {
		out.Firewall = firewall
	}
	return out
}
