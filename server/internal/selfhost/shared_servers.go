package selfhost

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
)

// Whoever added a server may let other accounts and teams use it, each for its own tunnels and relay traffic, with a code that works
// once. The server is its owner's: only they see its pairing and update it (serverScope); when they remove it, one of the others has it, or nobody. An added workspace has a row in
// selfhost_server_accounts with its own two switches, and passes the one check of who may use a node (selfhost_node_usable_v1,
// migration 960). The machine itself is never told: it runs what any of them needs.
//
// Neither side learns who else uses the node: the owner sees nothing of the others, and they see SharedServer and nothing else.

var (
	// ErrShareCode is the one answer for a code that is unknown, used, expired, or whose maker may no longer give it.
	ErrShareCode = errors.New("This code does not work. It is good for one use, within 15 minutes. Ask whoever gave it to you for a new one.")
	// ErrAlreadyShared leaves the code unused.
	ErrAlreadyShared = errors.New("You can already use this node.")
)

const (
	shareCodeLifetime = 15 * time.Minute
	shareCodeBytes    = 10 // 80 random bits, 16 characters
	shareCodesOpen    = 20 // unused codes of one server
	sharesPerServer   = 256
	sharesPerScope    = 256
)

var shareCodeEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// ShareCode is a code as its maker sees it, once.
type ShareCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// SharedServer is all a workspace learns about a server that somebody else lets it use.
type SharedServer struct {
	ServerID   string `json:"server_id"`
	Name       string `json:"name"`
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
	Address    string `json:"address"`
	Version    string `json:"version,omitempty"`
	Ready      bool   `json:"ready"`
	Tunnels    bool   `json:"tunnels"` // its own switch
	Relay      bool   `json:"relay"`   // its own switch
}

// ShareOffer is what a code gives, shown before it is used.
type ShareOffer struct {
	NodeName string `json:"node_name"`
	Region   string `json:"region"`
	// RegionInUse: the workspace has this region already, so its servers there and this one back each other up.
	RegionInUse bool `json:"region_in_use"`
}

// normalShareCode is a code as it was made, however it was typed.
func normalShareCode(typed string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(typed))
}

// CreateShareCode makes a code for server id. Only its hash is kept.
func (s *Service) CreateShareCode(ctx context.Context, actor, id string) (ShareCode, error) {
	scope, err := s.serverScope(ctx, actor, id, true)
	if err != nil {
		return ShareCode{}, err
	}
	raw := make([]byte, shareCodeBytes)
	rand.Read(raw)
	code := shareCodeEncoding.EncodeToString(raw)
	out := ShareCode{Code: code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:], ExpiresAt: s.now().UTC().Add(shareCodeLifetime)}
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if err := lockServer(ctx, tx, id, scope); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_share_codes WHERE server_id=$1 AND expires_at<=$2`, id, s.now().UTC()); err != nil {
			return err
		}
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM paperboat.selfhost_share_codes WHERE server_id=$1`, id).Scan(&open); err != nil {
			return err
		}
		if open >= shareCodesOpen {
			return &regionError{message: fmt.Sprintf("%d codes for this node are still unused. Wait until they expire.", open), base: ErrLimit}
		}
		_, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_share_codes(code_hash,server_id,created_by,expires_at) VALUES($1,$2,$3,$4)`, digest(code), id, actor, out.ExpiresAt)
		return err
	})
	if err != nil {
		return ShareCode{}, err
	}
	return out, nil
}

// lockServer serializes everything that decides who uses a server and what it runs.
func lockServer(ctx context.Context, tx *db.Tx, id string, owner Scope) error {
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM paperboat.selfhost_servers WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3 FOR UPDATE`, id, owner.Kind, owner.ID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrServerNotFound
	}
	return err
}

// offered is the server an unused code is for. The maker's right to share it is checked again here, not only when the code was made.
type offered struct {
	server, maker, name, region string
	owner                       Scope
}

func (s *Service) openShareCode(ctx context.Context, typed string) (offered, []byte, error) {
	var o offered
	code := normalShareCode(typed)
	if len(code) != shareCodeEncoding.EncodedLen(shareCodeBytes) {
		return o, nil, ErrShareCode
	}
	hash := digest(code)
	err := s.database.SQL().QueryRowContext(ctx, `SELECT v.server_id,c.created_by,v.name,v.region,v.scope_kind,v.scope_id FROM paperboat.selfhost_share_codes c
 JOIN paperboat.selfhost_servers v ON v.server_id=c.server_id JOIN paperboat.users u ON u.id=c.created_by AND u.status='active'
 WHERE c.code_hash=$1 AND c.expires_at>$2`, hash, s.now().UTC()).Scan(&o.server, &o.maker, &o.name, &o.region, &o.owner.Kind, &o.owner.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return o, nil, ErrShareCode
	}
	if err != nil {
		return o, nil, err
	}
	if _, err = s.authorizeScope(ctx, o.maker, o.owner, true, false); errors.Is(err, ErrUnauthorized) {
		return o, nil, ErrShareCode
	}
	return o, hash, err
}

// InspectShareCode says what a code gives scope, and leaves it unused.
func (s *Service) InspectShareCode(ctx context.Context, actor string, scope Scope, code string) (ShareOffer, error) {
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return ShareOffer{}, err
	}
	o, _, err := s.openShareCode(ctx, code)
	if err != nil {
		return ShareOffer{}, err
	}
	out := ShareOffer{NodeName: o.name, Region: o.region}
	err = s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_regions WHERE scope_kind=$1 AND scope_id=$2 AND slug=$3) OR EXISTS(SELECT 1 FROM (`+regionNodesSQL+`) x WHERE region=$3)`,
		scope.Kind, scope.ID, o.region).Scan(&out.RegionInUse)
	return out, err
}

// AddSharedServer uses a code: scope may send its tunnels and relay traffic over the server from now on. The code works once; a refusal
// for any reason leaves it unused.
func (s *Service) AddSharedServer(ctx context.Context, actor string, scope Scope, code string) (SharedServer, error) {
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return SharedServer{}, err
	}
	o, hash, err := s.openShareCode(ctx, code)
	if err != nil {
		return SharedServer{}, err
	}
	if o.owner == scope {
		return SharedServer{}, ErrAlreadyShared
	}
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if err := lockServer(ctx, tx, o.server, o.owner); errors.Is(err, ErrServerNotFound) {
			return ErrShareCode
		} else if err != nil {
			return err
		}
		used, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_share_codes WHERE code_hash=$1 AND server_id=$2 AND expires_at>$3`, hash, o.server, s.now().UTC())
		if err != nil {
			return err
		}
		if used.RowsAffected() != 1 {
			return ErrShareCode
		}
		return s.useServer(ctx, tx, actor, scope, o.server, o.name)
	})
	if err != nil {
		return SharedServer{}, portTaken(err)
	}
	edgeset.DrainWakesLogged(ctx, s.database)
	return s.sharedServer(ctx, scope, o.server)
}

// useServer adds scope to those who use server id, under its lock; the caller has checked that it is not the owner. ErrAlreadyShared
// changes nothing.
func (s *Service) useServer(ctx context.Context, tx *db.Tx, actor string, scope Scope, id, name string) error {
	var added bool
	var here, mine int
	if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(server_id=$1 AND scope_kind=$2 AND scope_id=$3),false),count(*) FILTER (WHERE server_id=$1),count(*) FILTER (WHERE scope_kind=$2 AND scope_id=$3)
 FROM paperboat.selfhost_server_accounts WHERE server_id=$1 OR (scope_kind=$2 AND scope_id=$3)`, id, scope.Kind, scope.ID).Scan(&added, &here, &mine); err != nil {
		return err
	}
	if added {
		return ErrAlreadyShared
	}
	if here >= sharesPerServer || mine >= sharesPerScope {
		return &regionError{message: fmt.Sprintf("A node can serve at most %d other accounts, and an account can use at most %d nodes of others.", sharesPerServer, sharesPerScope), base: ErrLimit}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id) VALUES($1,$2,$3)`, id, scope.Kind, scope.ID); err != nil {
		return err
	}
	for _, capability := range bothRoles {
		if _, err := settleRole(ctx, tx, id, capability, scope, true); err != nil {
			return err
		}
	}
	return s.auditShare(ctx, tx, "server.shared_added", id, name, actor, scope)
}

// auditShare writes what actor did in scope about a server, in scope's own activity: the other side sees nothing of it.
func (s *Service) auditShare(ctx context.Context, tx *db.Tx, event, server, name, actor string, scope Scope, changes ...audit.Change) error {
	return audit.NewWriter(s.database).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: event, ResourceType: "selfhost_installation", ResourceID: server, // the kind whose activity goes to the scope in the metadata

		TargetName: name, Changes: changes, Metadata: map[string]any{"name": name, "scope_kind": scope.Kind, "scope_id": scope.ID}})
}

const sharedServersSQL = `SELECT v.server_id,v.name,v.region,
 coalesce((SELECT r.display_name FROM paperboat.selfhost_regions r WHERE r.scope_kind=a.scope_kind AND r.scope_id=a.scope_id AND r.slug=v.region),v.region),
 v.address,coalesce((array_agg(c.version ORDER BY n.last_heartbeat_at DESC NULLS LAST) FILTER (WHERE c.version<>''))[1],''),
 coalesce(bool_or(` + installationReadySQL + `) FILTER (WHERE CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END OR NOT (a.runs_tunnels OR a.runs_relay)),false),a.runs_tunnels,a.runs_relay
 FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
 LEFT JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active'
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id LEFT JOIN paperboat.node_capacity c ON c.node_id=i.node_id
 WHERE a.scope_kind=$1 AND a.scope_id=$2 AND ($3='' OR a.server_id=$3)
 GROUP BY v.server_id,a.scope_kind,a.scope_id,a.runs_tunnels,a.runs_relay ORDER BY lower(v.name),v.server_id`

// ListSharedServers is the servers of others that scope may use.
func (s *Service) ListSharedServers(ctx context.Context, actor string, scope Scope) ([]SharedServer, error) {
	scope, err := s.regionScope(ctx, actor, scope, false)
	if err != nil {
		return nil, err
	}
	return s.readSharedServers(ctx, scope, "")
}

func (s *Service) readSharedServers(ctx context.Context, scope Scope, id string) ([]SharedServer, error) {
	rows, err := s.database.Pool().Query(ctx, sharedServersSQL, scope.Kind, scope.ID, id)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]SharedServer{}, rows, pgx.RowToStructByPos[SharedServer])
}

func (s *Service) sharedServer(ctx context.Context, scope Scope, id string) (SharedServer, error) {
	list, err := s.readSharedServers(ctx, scope, id)
	if err == nil && len(list) != 1 {
		err = ErrServerNotFound
	}
	if err != nil {
		return SharedServer{}, err
	}
	return list[0], nil
}

// SharedServerChange is what a workspace changes on a server of somebody else: only its own things. A nil field stays.
type SharedServerChange struct {
	Tunnels    *bool   `json:"tunnels"`
	Relay      *bool   `json:"relay"`
	RegionName *string `json:"region_name"`
}

// ChangeSharedServer turns scope's own switches, or renames the region for scope alone.
func (s *Service) ChangeSharedServer(ctx context.Context, actor string, scope Scope, id string, change SharedServerChange) (SharedServer, error) {
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return SharedServer{}, err
	}
	now, err := s.sharedServer(ctx, scope, id)
	if err != nil {
		return SharedServer{}, err
	}
	if change.RegionName != nil && *change.RegionName != now.RegionName {
		if _, err = s.RenameRegion(ctx, actor, scope, now.Region, *change.RegionName); err != nil {
			return SharedServer{}, err
		}
	}
	if err = s.changeShare(ctx, actor, scope, id, func(ctx context.Context, tx *db.Tx) ([]string, error) {
		var changes []audit.Change
		var turned []string
		for _, role := range []struct {
			capability, column string
			wanted             *bool
			now                bool
		}{{"tunnel", "runs_tunnels", change.Tunnels, now.Tunnels}, {"relay", "runs_relay", change.Relay, now.Relay}} {
			if role.wanted == nil {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE paperboat.selfhost_server_accounts SET `+role.column+`=$4 WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID, *role.wanted); err != nil {
				return nil, err
			}
			changes, turned = append(changes, audit.Change{Field: role.capability, Before: role.now, After: *role.wanted}), append(turned, role.capability)
		}
		if changes = audit.Changed(changes...); len(changes) == 0 {
			return nil, nil
		}
		return turned, s.auditShare(ctx, tx, "server.shared_changed", id, now.Name, actor, scope, changes...)
	}); err != nil {
		return SharedServer{}, err
	}
	return s.sharedServer(ctx, scope, id)
}

// LeaveSharedServer ends scope's use of a server of somebody else.
func (s *Service) LeaveSharedServer(ctx context.Context, actor string, scope Scope, id string) error {
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return err
	}
	now, err := s.sharedServer(ctx, scope, id)
	if err != nil {
		return err
	}
	return s.changeShare(ctx, actor, scope, id, func(ctx context.Context, tx *db.Tx) ([]string, error) {
		return bothRoles, errors.Join(removeShare(ctx, tx, id, scope), s.auditShare(ctx, tx, "server.shared_left", id, now.Name, actor, scope))
	})
}

var bothRoles = []string{"tunnel", "relay"}

func removeShare(ctx context.Context, tx *db.Tx, id string, scope Scope) error {
	gone, err := tx.Exec(ctx, `DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID)
	if err == nil && gone.RowsAffected() != 1 {
		return ErrServerNotFound
	}
	return err
}

// changeShare runs change under the server's lock and settles the roles it returns for scope. The caller has authorized actor.
func (s *Service) changeShare(ctx context.Context, actor string, scope Scope, id string, change func(context.Context, *db.Tx) ([]string, error)) error {
	var drained []string
	err := s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		drained = nil // the transaction may be replayed
		var owner Scope
		err := tx.QueryRow(ctx, `SELECT scope_kind,scope_id FROM paperboat.selfhost_servers WHERE server_id=$1 FOR UPDATE`, id).Scan(&owner.Kind, &owner.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrServerNotFound
		}
		if err != nil {
			return err
		}
		roles, err := change(ctx, tx)
		if err != nil {
			return err
		}
		for _, capability := range roles {
			var here, on bool
			if err = tx.QueryRow(ctx, `SELECT count(*)>0,coalesce(bool_or(CASE $4::text WHEN 'tunnel' THEN runs_tunnels ELSE runs_relay END),false)
 FROM paperboat.selfhost_server_accounts WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID, capability).Scan(&here, &on); err != nil {
				return err
			}
			node, err := settleRole(ctx, tx, id, capability, scope, on)
			if err != nil {
				return err
			}
			if node != "" {
				drained = append(drained, node)
				if !here { // unlike a switch turned off, nothing of scope's goes on until the drain ends
					if err = leaveRole(ctx, tx, id, capability, scope); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return portTaken(err)
	}
	s.afterRoleChange(ctx, scope, drained...)
	return nil
}

// serverRunsSQL is whether anyone needs a role of the server aliased v: its owner or an account it is shared with.
const (
	serverRunsTunnelsSQL = `(v.runs_tunnels OR EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts sa WHERE sa.server_id=v.server_id AND sa.runs_tunnels))`
	serverRunsRelaySQL   = `(v.runs_relay OR EXISTS(SELECT 1 FROM paperboat.selfhost_server_accounts sa WHERE sa.server_id=v.server_id AND sa.runs_relay))`
)

// settleRole makes a server do what everyone who uses it wants, after scope's switch for capability was stored as on, under the server's
// lock. The last one to turn a role off drains its node, whose id is returned to wake its machines after the commit. While others go on
// using it, nothing of theirs is touched: only scope's work leaves.
func settleRole(ctx context.Context, tx *db.Tx, server, capability string, scope Scope, on bool) (drained string, err error) {
	var node string
	var wanted, draining bool
	runs := serverRunsTunnelsSQL
	if capability == "relay" {
		runs = serverRunsRelaySQL
	}
	err = tx.QueryRow(ctx, `SELECT n.id,`+runs+`,n.drain_deadline IS NOT NULL FROM paperboat.selfhost_servers v JOIN paperboat.selfhost_installations i ON i.server_id=v.server_id AND i.state='active' AND i.capability=$2
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE v.server_id=$1 AND n.state<>'retired'`, server, capability).Scan(&node, &wanted, &draining)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil // adding it stopped half way: there is no such role to change
	}
	if err != nil {
		return "", err
	}
	if wanted && draining {
		if err = nodedrain.Resume(ctx, tx, node); err != nil {
			return "", err
		}
	}
	switch {
	case !wanted && !draining:
		// Whoever turned it off last keeps it until the drain ends (selfhost_node_scopes); the others left before.
		last := "tunnels_last"
		if capability == "relay" {
			last = "relay_last"
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.selfhost_servers SET `+last+`=$2 WHERE server_id=$1`, server, scope.Kind+":"+scope.ID); err != nil {
			return "", err
		}
		return node, drainAndMove(ctx, tx, node)
	case on:
		return "", startUsing(ctx, tx, node, capability, scope)
	case wanted:
		if capability == "tunnel" {
			if err = repinPlacements(ctx, tx, node, &scope); err != nil {
				return "", err
			}
		}
		err = leaveRole(ctx, tx, server, capability, scope)
	}
	return "", err
}

func leaveRole(ctx context.Context, tx *db.Tx, server, capability string, scope Scope) error {
	_, err := tx.Exec(ctx, `SELECT paperboat.selfhost_leave_v1($1,$2,$3,$4,make_interval(secs=>$5::float8))`, server, capability, scope.Kind, scope.ID, relaylimits.PoolHandoverGrace.Seconds())
	return err
}

// startUsing takes a server's edge into the workspace's pool when the region is one of its pair, or its relay into its peers' relays.
func startUsing(ctx context.Context, tx *db.Tx, node, capability string, scope Scope) error {
	if capability == "tunnel" {
		ws := edgeset.Scope{Kind: scope.Kind, ID: scope.ID}
		if err := edgeset.LockWorkspace(ctx, tx, ws); err != nil {
			return err
		}
		if err := syncTunnelPool(ctx, tx, ws); err != nil {
			return err
		}
		return edgeset.EnqueueWake(ctx, tx, ws)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.relay_pool_handovers WHERE node_id=$1 AND paperboat.node_pool_eligible(node_id,account_id,'relay')`, node); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, revokeIneligibleSQL, scope.Kind, scope.ID)
	return err
}

// afterRoleChange follows a committed change. Everything that keeps workspaces apart is in the transaction; this only makes the change
// felt sooner, so a failure is logged and the periodic work catches up.
func (s *Service) afterRoleChange(ctx context.Context, scope Scope, drained ...string) {
	// Left out of the transaction because it can be refused: a public port of scope may be taken where its tunnel has to move. That is
	// for scope to solve, and must not keep it on a server it stopped using.
	err := s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ws := edgeset.Scope{Kind: scope.Kind, ID: scope.ID}
		if err := edgeset.LockWorkspace(ctx, tx, ws); err != nil {
			return err
		}
		return syncTunnelPool(ctx, tx, ws)
	})
	if err != nil {
		slog.WarnContext(ctx, "selfhost_pool_not_followed", "scope_kind", scope.Kind, "error", err)
	}
	edgeset.DrainWakesLogged(ctx, s.database)
	for _, node := range drained {
		if err := nodedrain.Wake(ctx, s.database.Pool(), node); err != nil {
			slog.WarnContext(ctx, "selfhost_drain_move_wake_failed", "node", node, "error", err)
		}
	}
}
