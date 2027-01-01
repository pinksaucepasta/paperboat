package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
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
	// On is the workspace's own switch; it can still run for another account that has the server. A role that was turned off keeps running until Until, while its work moves away.
	On    bool       `json:"on"`
	Ready bool       `json:"ready"`
	Until *time.Time `json:"until,omitempty"`
}

// Server is one server as the console lists it.
type Server struct {
	ServerID string `json:"server_id"` // never changes
	// ID, Name, Region and CreatedAt (when it was added) are the workspace's own; others who have the node see theirs.
	ID        string    `json:"id"`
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

const serversSQL = `SELECT v.server_id,a.slug,a.name,a.region,v.address,a.created_at,a.runs_tunnels,a.runs_relay,` + serverRunsTunnelsSQL + `,` + serverRunsRelaySQL + `,
 v.ports,v.ports_firewall,v.ports_checked_at,v.ports_requested_at IS NOT NULL,
 coalesce(bool_and(i.claim_complete),false),
 coalesce(bool_or(` + installationReadySQL + `) FILTER (WHERE i.capability='tunnel'),false),coalesce(bool_or(` + installationReadySQL + `) FILTER (WHERE i.capability='relay'),false),
 max(` + roleUntilSQL + `) FILTER (WHERE i.capability='tunnel'),max(` + roleUntilSQL + `) FILTER (WHERE i.capability='relay'),
 max(n.last_heartbeat_at),
 coalesce((array_agg(c.version ORDER BY n.last_heartbeat_at DESC NULLS LAST) FILTER (WHERE c.version<>''))[1],''),
 CASE WHEN v.scope_kind='global' THEN to_jsonb(array_remove(array_agg(i.node_id ORDER BY i.capability DESC),NULL)) END,
 (SELECT to_jsonb(u) FROM paperboat.selfhost_update_requests u WHERE u.node_id=ANY(array_agg(i.node_id)) ORDER BY u.updated_at DESC LIMIT 1)
 FROM paperboat.selfhost_server_scopes a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
 LEFT JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active'
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE a.scope_kind=$1 AND a.scope_id=$2 AND ($3='' OR a.server_id=$3)
 GROUP BY v.server_id,a.slug,a.name,a.region,a.created_at,a.runs_tunnels,a.runs_relay ORDER BY lower(a.name),v.server_id LIMIT $4 OFFSET $5`

// ListServers is a page of the servers the scope has, by name, whoever else has them too.
func (s *Service) ListServers(ctx context.Context, actor string, scope Scope, operator bool, limit, offset int) (paging.Page[Server], error) {
	scope, err := s.nodeScope(ctx, actor, scope, false, operator)
	if err != nil {
		return paging.Page[Server]{}, err
	}
	var total int
	if err := s.database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.selfhost_server_scopes a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
 WHERE a.scope_kind=$1 AND a.scope_id=$2`, scope.Kind, scope.ID).Scan(&total); err != nil {
		return paging.Page[Server]{}, err
	}
	list, err := s.readServers(ctx, scope, "", limit, offset)
	if err != nil {
		return paging.Page[Server]{}, err
	}
	return paging.ByOffset(list, limit, offset, total), nil
}

// GetServer reads one server the scope has.
func (s *Service) GetServer(ctx context.Context, actor string, scope Scope, id string, operator bool) (Server, error) {
	scope, err := s.serverScope(ctx, actor, scope, id, false, operator)
	if err != nil {
		return Server{}, err
	}
	return s.readServer(ctx, scope, id)
}

func (s *Service) readServer(ctx context.Context, scope Scope, id string) (Server, error) {
	list, err := s.readServers(ctx, scope, id, 1, 0)
	if err == nil && len(list) == 0 {
		err = ErrServerNotFound
	}
	if err != nil {
		return Server{}, err
	}
	return list[0], nil
}

func (s *Service) readServers(ctx context.Context, scope Scope, id string, limit, offset int) (out []Server, returnErr error) {
	rows, err := s.database.SQL().QueryContext(ctx, serversSQL, scope.Kind, scope.ID, id, limit, offset)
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

// serverScope authorizes actor for scope, and scope for server id. Everyone who has a server may do the same with it. One that does not
// exist and one the scope does not have answer alike.
func (s *Service) serverScope(ctx context.Context, actor string, scope Scope, id string, write, operator bool) (Scope, error) {
	scope, err := s.nodeScope(ctx, actor, scope, write, operator)
	if err != nil {
		return scope, err
	}
	var has bool
	if err = s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3)`, id, scope.Kind, scope.ID).Scan(&has); err == nil && !has {
		err = ErrServerNotFound
	}
	return scope, err
}

// ServerChange is what a workspace changes on a server: its name and switches, each for itself alone. A nil field stays.
// The ID is fixed once the node exists because it forms the node's address.
type ServerChange struct {
	Name    *string `json:"name"`
	Tunnels *bool   `json:"tunnels"`
	Relay   *bool   `json:"relay"`
}

var errServerName = invalidRegion("Name the node with 1 to %d characters.", serverNameMax)

// serverIDFree refuses a typed ID that another server of scope has.
func serverIDFree(find finder, scope Scope, slug, except string) error {
	err := find(`SELECT 1 FROM paperboat.selfhost_server_scopes WHERE scope_kind=$1 AND scope_id=$2 AND slug=$3 AND server_id<>$4 LIMIT 1`, scope.Kind, scope.ID, slug, except)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		err = &regionError{message: fmt.Sprintf("Another node is %q already. Choose another node ID.", slug), base: ErrServerExists}
	}
	return err
}

// ChangeServer renames a server or changes what it runs for scope.
func (s *Service) ChangeServer(ctx context.Context, actor string, scope Scope, id string, change ServerChange, operator bool) (Server, error) {
	scope, err := s.serverScope(ctx, actor, scope, id, true, operator)
	if err != nil {
		return Server{}, err
	}
	now, err := s.readServer(ctx, scope, id)
	if err != nil {
		return Server{}, err
	}
	if change.Name != nil {
		name := *change.Name
		if !validLabel(name, serverNameMax) {
			return Server{}, errServerName
		}
		err = s.withRegionTx(ctx, actor, scope, func(tx *sql.Tx) error {
			if err := lockServerSQL(ctx, tx, id, scope); err != nil {
				return err
			}
			for _, table := range serverRowTables {
				if _, err := tx.ExecContext(ctx, `UPDATE paperboat.`+table+` SET name=$4 WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID, name); err != nil {
					return err
				}
			}
			if operator { // a node for everyone has one name, which the admin panel reads from its installations
				if _, err := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_installations SET name=$2 WHERE server_id=$1`, id, name); err != nil {
					return err
				}
			}
			if name == now.Name {
				return nil
			}
			return audit.WriteSQLTx(ctx, tx, shareEvent("server.changed", id, name, actor, scope, audit.Changed(audit.Change{Field: "name", Before: now.Name, After: name})...))
		})
		if err != nil {
			return Server{}, err
		}
	}
	if err = s.setRoles(ctx, actor, scope, now, change); err != nil {
		return Server{}, err
	}
	return s.readServer(ctx, scope, id)
}

// serverRowTables are where a workspace's own row about a server can be: it is in one of them.
var serverRowTables = []string{"selfhost_servers", "selfhost_server_accounts"}

// setRoles turns the roles of a server on or off for scope. Off moves scope's work to its other servers; when nobody else needs the role
// its node drains, and pbh stops it once the drain's deadline has passed (ServerRun). On takes it back into service. The ports are
// checked again for what runs now.
func (s *Service) setRoles(ctx context.Context, actor string, scope Scope, now Server, change ServerChange) error {
	var changes []audit.Change
	var turned, store []string
	turn := func(capability, column string, wanted *bool, now bool) {
		if wanted == nil || *wanted == now {
			return
		}
		changes, turned = append(changes, audit.Change{Field: capability, Before: now, After: *wanted}), append(turned, capability)
		for _, table := range serverRowTables {
			store = append(store, fmt.Sprintf(`UPDATE paperboat.%s SET %s=%t WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, table, column, *wanted))
		}
	}
	turn("tunnel", "runs_tunnels", change.Tunnels, now.Tunnels.On)
	turn("relay", "runs_relay", change.Relay, now.Relay.On)
	if len(turned) == 0 {
		return nil
	}
	return s.changeShare(ctx, actor, scope, now.ServerID, func(ctx context.Context, tx *db.Tx) ([]string, error) {
		if scope.Kind == "global" {
			if err := changeGlobalRoles(ctx, tx, now, changes); err != nil {
				return nil, err
			}
		}
		for _, change := range changes {
			if change.After == true {
				if err := hasRoom(findTx(ctx, tx), scope, now.ServerID, change.Field); err != nil {
					return nil, err
				}
			}
		}
		for _, update := range store {
			if _, err := tx.Exec(ctx, update, now.ServerID, scope.Kind, scope.ID); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE paperboat.selfhost_servers SET ports_requested_at=now() WHERE server_id=$1`, now.ServerID); err != nil {
			return nil, err
		}
		return turned, s.auditShare(ctx, tx, "server.changed", now.ServerID, now.Name, actor, scope, changes...)
	})
}

// changeGlobalRoles checks a change of what a node for everyone runs: its region's last serving edge stays on.
func changeGlobalRoles(ctx context.Context, tx *db.Tx, of Server, changes []audit.Change) error {
	for _, change := range changes {
		var node string
		err := tx.QueryRow(ctx, `SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability=$2 AND state='active'`, of.ServerID, change.Field).Scan(&node)
		if errors.Is(err, sql.ErrNoRows) && of.Paired {
			return &regionError{message: "This node was installed without that role. Remove it, then add it again.", base: ErrInvalid}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrServerNotFound
		}
		if err != nil {
			return err
		}
		if change.Field == "tunnel" && change.After == false {
			if err = nodedrain.RefuseLastServingEdge(ctx, tx, node); err != nil {
				return err
			}
		}
		// The panel's other buttons for this node were drawn from the state before it.
		if _, err = tx.Exec(ctx, `UPDATE paperboat.control_tunnel_nodes SET operator_revision=operator_revision+1 WHERE id=$1`, node); err != nil {
			return err
		}
	}
	return nil
}

// RemoveServer takes a server out of scope. It goes on for the others who have it. With nobody left both roles stop, and the machine
// stays paired and idle: only pbh uninstall on it ends that. A node for everyone is nobody else's, and is removed itself.
func (s *Service) RemoveServer(ctx context.Context, actor string, scope Scope, id string, operator bool) error {
	scope, err := authorizeRemoval(s.serverScope(ctx, actor, scope, id, true, operator)) // changeShare finds out whether the scope has it
	if err != nil {
		return err
	}
	if operator {
		return s.removeGlobalServer(ctx, actor, scope, id)
	}
	return s.changeShare(ctx, actor, scope, id, func(ctx context.Context, tx *db.Tx) ([]string, error) {
		var name string
		var first bool
		if err := tx.QueryRow(ctx, `SELECT a.name,v.scope_kind=$2 AND v.scope_id=$3 FROM paperboat.selfhost_server_scopes a JOIN paperboat.selfhost_servers v USING(server_id)
 WHERE a.server_id=$1 AND a.scope_kind=$2 AND a.scope_id=$3`, id, scope.Kind, scope.ID).Scan(&name, &first); err != nil {
			return nil, err
		}
		if first {
			if _, err := tx.Exec(ctx, `SELECT paperboat.selfhost_hand_over_v1($1)`, id); err != nil {
				return nil, err
			}
		}
		gone, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID)
		if err != nil {
			return nil, err
		}
		if gone.RowsAffected() != 1 {
			return nil, ErrServerNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_share_codes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID); err != nil {
			return nil, err
		}
		return bothRoles, s.auditShare(ctx, tx, installationRemovedEvent, id, name, actor, scope)
	})
}

func (s *Service) removeGlobalServer(ctx context.Context, actor string, scope Scope, id string) error {
	return portTaken(s.withRegionTx(ctx, actor, scope, func(tx *sql.Tx) error {
		if err := lockServerSQL(ctx, tx, id, scope); err != nil {
			return err
		}
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(id ORDER BY id),'[]') FROM paperboat.selfhost_installations WHERE server_id=$1 AND state='active'`, id).Scan(&raw); err != nil {
			return err
		}
		var installations []string
		if err := json.Unmarshal(raw, &installations); err != nil {
			return err
		}
		if err := refuseLastServing(ctx, tx, id); err != nil {
			return err
		}
		for _, installation := range installations {
			if err := removeTx(ctx, tx, installation, actor, scope); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, id)
		return err
	}))
}

// refuseLastServing is nodedrain.RefuseLastServingEdge for a server that is about to go.
func refuseLastServing(ctx context.Context, tx *sql.Tx, server string) error {
	var node string
	var last bool
	err := tx.QueryRowContext(ctx, `SELECT node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND capability='tunnel' AND state='active'`, server).Scan(&node)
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
func (s *Service) UpdateServer(ctx context.Context, actor string, scope Scope, id, target string, operator bool) (Server, error) {
	if target == "" || len(target) > 64 {
		return Server{}, ErrInvalid
	}
	scope, err := s.serverScope(ctx, actor, scope, id, true, operator)
	if err != nil {
		return Server{}, err
	}
	// pbh checks in as its tunnel node when it has one (containers.OpenUpdateNode).
	var installation, node string
	err = s.database.SQL().QueryRowContext(ctx, `SELECT id,node_id FROM paperboat.selfhost_installations WHERE server_id=$1 AND state='active' ORDER BY capability DESC LIMIT 1`, id).Scan(&installation, &node)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, err
	}
	if _, err = s.requestUpdate(ctx, actor, scope, installation, node, target); err != nil {
		return Server{}, err
	}
	return s.readServer(ctx, scope, id)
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
