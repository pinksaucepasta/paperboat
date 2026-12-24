package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// A server is one machine a workspace added to one of its regions (selfhost_servers). It is always paired for both roles, each an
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
 (SELECT to_jsonb(u) FROM paperboat.selfhost_update_requests u WHERE u.node_id=ANY(array_agg(i.node_id)) ORDER BY u.updated_at DESC LIMIT 1)
 FROM paperboat.selfhost_servers v
 LEFT JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active'
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE v.scope_kind=$1 AND v.scope_id=$2 AND ($3='' OR v.server_id=$3)
 GROUP BY v.server_id ORDER BY lower(v.name),v.server_id`

// ListServers reads the scope's servers by name (a scope holds at most 256 installations, two a server).
func (s *Service) ListServers(ctx context.Context, actor string, scope Scope) ([]Server, error) {
	scope, err := s.regionScope(ctx, actor, scope, false)
	if err != nil {
		return nil, err
	}
	return s.readServers(ctx, scope, "")
}

// GetServer reads one server of whoever may see it.
func (s *Service) GetServer(ctx context.Context, actor, id string) (Server, error) {
	scope, err := s.serverScope(ctx, actor, id, false)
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
		var ports, update []byte
		var checked sql.NullTime
		var checking, runsTunnels, runsRelay bool
		var firewall string
		if err = rows.Scan(&v.ServerID, &v.ID, &v.Name, &v.Region, &v.Address, &v.CreatedAt, &v.Tunnels.On, &v.Relay.On, &runsTunnels, &runsRelay, &ports, &firewall, &checked, &checking,
			&v.Paired, &v.Tunnels.Ready, &v.Relay.Ready, &v.Tunnels.Until, &v.Relay.Until, &v.LastSeenAt, &v.Version, &update); err != nil {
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
func (s *Service) serverScope(ctx context.Context, actor, id string, write bool) (Scope, error) {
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
	if _, err = s.authorizeScope(ctx, actor, scope, false, false); errors.Is(err, ErrUnauthorized) {
		return scope, ErrServerNotFound
	}
	if err == nil && write {
		_, err = s.authorizeScope(ctx, actor, scope, true, false)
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
func (s *Service) ChangeServer(ctx context.Context, actor, id string, change ServerChange) (Server, error) {
	now, err := s.GetServer(ctx, actor, id)
	if err != nil {
		return Server{}, err
	}
	scope, err := s.serverScope(ctx, actor, id, true)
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
			_, err := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_installations SET name=$2 WHERE server_id=$1`, id, name)
			return err
		})
		if err != nil {
			return Server{}, err
		}
	}
	if change.Tunnels != nil && *change.Tunnels != now.Tunnels.On {
		if err = s.setRole(ctx, actor, scope, id, "tunnel", *change.Tunnels); err != nil {
			return Server{}, err
		}
	}
	if change.Relay != nil && *change.Relay != now.Relay.On {
		if err = s.setRole(ctx, actor, scope, id, "relay", *change.Relay); err != nil {
			return Server{}, err
		}
	}
	return s.GetServer(ctx, actor, id)
}

// setRole turns one role of a server on or off for its owner. Off drains its node and moves its work to the workspace's other servers, and
// pbh stops the role once the drain's deadline has passed (ServerRun); while an account it is shared with needs the role, only the
// owner's work leaves (settleRole). On takes it back into service. The ports are checked again for what runs now.
func (s *Service) setRole(ctx context.Context, actor string, scope Scope, server, capability string, on bool) error {
	var installation string
	err := s.database.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability=$2 AND state='active'`, server, capability).Scan(&installation)
	if errors.Is(err, sql.ErrNoRows) {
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
	_, err = s.changeNodeState(ctx, actor, installation, false, func(ctx context.Context, tx *db.Tx, _ string) error {
		drained = nil // the transaction may be replayed
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, store, server, on); err != nil { // also locks the server
			return err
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

// errOthersUseServer: the server goes to one of the accounts it is shared with, not away.
var errOthersUseServer = errors.New("other accounts use this server")

// RemoveServer takes a server out of its workspace. While others use it, it goes on for them and one of them has it from now on;
// else it and both its roles are removed.
func (s *Service) RemoveServer(ctx context.Context, actor, id string) error {
	scope, err := s.serverScope(ctx, actor, id, true)
	if err != nil {
		return err
	}
	if err = s.removeUnsharedServer(ctx, actor, scope, id); !errors.Is(err, errOthersUseServer) {
		return err
	}
	return s.changeShare(ctx, actor, scope, id, func(ctx context.Context, tx *db.Tx) ([]string, error) {
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return nil, err
		}
		var handed bool
		var name string
		if err := tx.QueryRow(ctx, `SELECT name,paperboat.selfhost_hand_over_v1(server_id) FROM paperboat.selfhost_servers WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID).Scan(&name, &handed); err != nil {
			return nil, err
		}
		if !handed { // the last of the others left just now, or a port number stands in the way for each of them
			return nil, &InvalidPairError{"The node could not be handed to the others who use it. Try again later."}
		}
		return bothRoles, errors.Join(removeShare(ctx, tx, id, scope), s.auditShare(ctx, tx, installationRemovedEvent, id, name, actor, scope))
	})
}

func (s *Service) removeUnsharedServer(ctx context.Context, actor string, scope Scope, id string) (returnErr error) {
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
	// Two statements: the second sees an account that was added while the first waited for the lock.
	if _, err = tx.ExecContext(ctx, `SELECT 1 FROM paperboat.selfhost_servers WHERE server_id=$1 FOR UPDATE`, id); err != nil {
		return err
	}
	var shared bool
	var raw []byte
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts WHERE server_id=$1),
 (SELECT coalesce(json_agg(id ORDER BY id),'[]') FROM paperboat.selfhost_installations WHERE server_id=$1 AND state='active')`, id).Scan(&shared, &raw); err != nil {
		return err
	}
	if shared {
		return errOthersUseServer
	}
	var installations []string
	if err = json.Unmarshal(raw, &installations); err != nil {
		return err
	}
	for _, installation := range installations {
		if err = removeTx(ctx, tx, installation, actor, scope); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, id); err != nil {
		return err
	}
	return portTaken(tx.Commit())
}

// UpdateServer asks pbh on the server to update to target at its next check-in.
func (s *Service) UpdateServer(ctx context.Context, actor, id, target string) (Server, error) {
	if _, err := s.serverScope(ctx, actor, id, true); err != nil {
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
	if _, err = s.RequestUpdate(ctx, actor, installation, false, target); err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, actor, id)
}

// ServerRun is what pbh is to run on a server now, and whether it still has to do its part of a port check.
type ServerRun struct {
	Tunnels    bool `json:"tunnels"`
	Relay      bool `json:"relay"`
	CheckPorts bool `json:"check_ports"`
}

// serverRun reads what the server that node belongs to runs: a role that was turned off runs until its drain ends. nil: node is
// Paperboat's own, which runs what it was installed with. The ports are checked once the roles are up, or after three minutes without.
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
