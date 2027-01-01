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
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
)

// Several accounts and teams can have one server, each for its own tunnels and relay traffic: whoever has it makes a
// code that works once, and whoever uses it has it too. All may do the same with it (serverScope). Version, ports and
// address are the server's; name, region, ID, the two switches, when it was added and removing it are each one's own.
// One holder is in selfhost_servers, the others in selfhost_server_accounts (selfhost_server_scopes is all of them), and
// only selfhost_hand_over_v1 depends on who is where. Traffic passes one check (selfhost_node_usable_v1).
// The machine is never told: it runs what any of them needs.
//
// Nobody learns who else has a server.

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

	// The nodes of one workspace, all its regions together, and Paperboat's own together: a name lists so many edges, and a machine is
	// told of so many relays. A node with both roles counts once in each.
	edgesPerScope  = tunnelcert.MaxDesiredAddressRecords
	relaysPerScope = peernetwork.MaxRegionalCandidates
	nodesPerScope  = edgesPerScope + relaysPerScope
)

var shareCodeEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// ShareCode is a code as its maker sees it, once.
type ShareCode struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// normalShareCode is a code as it was made, however it was typed.
func normalShareCode(typed string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(typed))
}

// CreateShareCode makes a code for server id. Only its hash is kept.
func (s *Service) CreateShareCode(ctx context.Context, actor string, scope Scope, id string) (ShareCode, error) {
	scope, err := s.serverScope(ctx, actor, scope, id, true, false)
	if err != nil {
		return ShareCode{}, err
	}
	if err = s.confirmed(ctx, actor, scope); err != nil {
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
		var open int // of scope's alone: the others' would say that there are others
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM paperboat.selfhost_share_codes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID).Scan(&open); err != nil {
			return err
		}
		if open >= shareCodesOpen {
			return &regionError{message: fmt.Sprintf("%d codes for this node are still unused. Wait until they expire.", open), base: ErrLimit}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_share_codes(code_hash,server_id,scope_kind,scope_id,created_by,expires_at) VALUES($1,$2,$3,$4,$5,$6)`, digest(code), id, scope.Kind, scope.ID, actor, out.ExpiresAt); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(name),'') FROM paperboat.selfhost_server_accounts WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID).Scan(&name); err != nil {
			return err
		}
		return s.auditShare(ctx, tx, "server.share_code_created", id, name, actor, scope)
	})
	if err != nil {
		return ShareCode{}, err
	}
	return out, nil
}

// lockServer serializes everything that decides who has a server and what it runs. scope has to have it.
func lockServer(ctx context.Context, tx *db.Tx, id string, scope Scope) error {
	return lockServerRow(findTx(ctx, tx), id, scope)
}

// lockServerSQL is lockServer in a database/sql transaction.
func lockServerSQL(ctx context.Context, tx *sql.Tx, id string, scope Scope) error {
	return lockServerRow(findSQL(ctx, tx), id, scope)
}

// finder runs a query that selects 1, in either kind of transaction. No row is sql.ErrNoRows, which pgx's own matches too.
type finder func(query string, args ...any) error

// hasRoom refuses one more of what in scope: "node", or one that runs "tunnel" or "relay". server is the node that is to run it, "" when
// it is not stored yet; one that was installed without that role always has room. Under the scope's lock.
func hasRoom(find finder, scope Scope, server, what string) error {
	limit, names, args := nodesPerScope, "nodes", []any{scope.Kind, scope.ID, nodesPerScope}
	query := `SELECT 1 WHERE $3>(SELECT count(*) FROM paperboat.selfhost_server_scopes WHERE scope_kind=$1 AND scope_id=$2)
 +(SELECT count(DISTINCT installation_public_key) FROM paperboat.selfhost_installations WHERE scope_kind=$1 AND scope_id=$2 AND state='active' AND server_id IS NULL)`
	if what != "node" {
		if limit, names = edgesPerScope, "edges"; what == "relay" {
			limit, names = relaysPerScope, "relays"
		}
		args = []any{scope.Kind, scope.ID, limit, what, server}
		query = `SELECT 1 WHERE ($5::text<>'' AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations WHERE server_id=$5 AND capability=$4 AND state='active'))
 OR $3>(SELECT count(*) FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  LEFT JOIN paperboat.selfhost_server_scopes v ON v.server_id=i.server_id AND v.scope_kind=$1 AND v.scope_id=$2
  WHERE i.state='active' AND i.capability=$4 AND n.state<>'retired' AND (i.scope_kind=$1 AND i.scope_id=$2 OR v.server_id IS NOT NULL)
   AND coalesce(CASE $4::text WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true)
   AND ($1='global' OR NOT EXISTS(SELECT 1 FROM paperboat.managed_node_authority m WHERE m.node_id=n.id)))`
	}
	err := find(query, args...)
	if errors.Is(err, sql.ErrNoRows) {
		full := fmt.Sprintf("This workspace already has %d %s", limit, names)
		if scope.Kind == "global" {
			full = fmt.Sprintf("Paperboat already has %d %s for everyone", limit, names)
		}
		return &regionError{message: full + ", the most it can have.", full: full, base: ErrLimit}
	}
	return err
}

// place is what a node that is added runs: a role without room stays off until it is switched on.
type place struct {
	tunnel, relay bool
	full          *regionError // why one is off
}

func (p place) runs(capability string) bool {
	if capability == "relay" {
		return p.relay
	}
	return p.tunnel
}

func (p place) notice() string {
	switch {
	case p.full == nil:
		return ""
	case p.relay:
		return p.full.full + ". The new node will run a relay only."
	}
	return p.full.full + ". The new node will run an edge only."
}

// placeFor refuses a node in scope that there is no room for, or none for either of its roles. server is as in hasRoom.
func placeFor(find finder, scope Scope, server string) (place, error) {
	if err := hasRoom(find, scope, server, "node"); err != nil {
		return place{}, err
	}
	edge, relay := hasRoom(find, scope, server, "tunnel"), hasRoom(find, scope, server, "relay")
	out := place{tunnel: edge == nil, relay: relay == nil}
	for _, err := range []error{edge, relay} {
		if err != nil && !errors.As(err, &out.full) {
			return place{}, err
		}
	}
	if edge != nil && relay != nil {
		first := edge.(*regionError)
		return place{}, &regionError{message: first.full + ". " + relay.Error(), full: first.full, base: ErrLimit}
	}
	return out, nil
}

func findTx(ctx context.Context, tx *db.Tx) finder {
	return func(query string, args ...any) error {
		var one int
		return tx.QueryRow(ctx, query, args...).Scan(&one)
	}
}

func findSQL(ctx context.Context, tx sqlQuerier) finder {
	return func(query string, args ...any) error {
		var one int
		return tx.QueryRowContext(ctx, query, args...).Scan(&one)
	}
}

func lockServerRow(find finder, id string, scope Scope) error {
	err := find(`SELECT 1 FROM paperboat.selfhost_servers WHERE server_id=$1 FOR UPDATE`, id)
	if err == nil { // read under the lock
		err = find(`SELECT 1 FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrServerNotFound
	}
	return err
}

// offered is the server an unused code is for. The maker's right to share it is checked again here, not only when the code was made.
type offered struct {
	server, maker string
	by            Scope // where it was made
}

func (s *Service) openShareCode(ctx context.Context, typed string) (offered, []byte, error) {
	var o offered
	code := normalShareCode(typed)
	if len(code) != shareCodeEncoding.EncodedLen(shareCodeBytes) {
		return o, nil, ErrShareCode
	}
	hash := digest(code)
	err := s.database.SQL().QueryRowContext(ctx, `SELECT v.server_id,c.created_by,c.scope_kind,c.scope_id FROM paperboat.selfhost_share_codes c
 JOIN paperboat.selfhost_servers v ON v.server_id=c.server_id JOIN paperboat.users u ON u.id=c.created_by AND u.status='active'
 WHERE c.code_hash=$1 AND c.expires_at>$2`, hash, s.now().UTC()).Scan(&o.server, &o.maker, &o.by.Kind, &o.by.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return o, nil, ErrShareCode
	}
	if err != nil {
		return o, nil, err
	}
	if _, err = s.scopeRight(ctx, o.maker, o.by, true, false); err == nil {
		err = s.refuseSuspended(ctx, o.by)
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, teams.ErrSuspended) { // a suspended team is not for others to know
		return o, nil, ErrShareCode
	}
	return o, hash, err
}

// lockSharer keeps the maker of a code one who may give it until the transaction ends.
func lockSharer(find finder, o offered) error {
	err := lockMaker(find, &joining{maker: o.maker, scope: o.by})
	if err == nil {
		err = lockTeamWrite(find, o.maker, o.by)
	}
	if err == nil && o.by.Kind == "team" {
		err = find(`SELECT 1 FROM paperboat.teams WHERE team_id=$1 AND NOT suspended`, o.by.ID)
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, sql.ErrNoRows) {
		return ErrShareCode
	}
	return err
}

// InspectShareCode says whether scope can use a code, and leaves it unused. It says nothing about the node: whoever made the code
// calls it what they like.
func (s *Service) InspectShareCode(ctx context.Context, actor string, scope Scope, code string) error {
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return err
	}
	o, _, err := s.openShareCode(ctx, code)
	if err != nil {
		return err
	}
	var has bool
	if err = s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3)`, o.server, scope.Kind, scope.ID).Scan(&has); err == nil && has {
		err = ErrAlreadyShared
	}
	return err
}

// AddSharedServer uses a code: scope has the server too from now on, called name, in region, which is one of its own, under the node
// ID node there. The code works once; a refusal for any reason leaves it unused.
func (s *Service) AddSharedServer(ctx context.Context, actor string, scope Scope, code, region, node, name string) (Server, error) {
	name = strings.TrimSpace(name)
	if !validLabel(name, serverNameMax) {
		return Server{}, errServerName
	}
	scope, err := s.regionScope(ctx, actor, scope, true)
	if err != nil {
		return Server{}, err
	}
	if err = s.confirmed(ctx, actor, scope); err != nil {
		return Server{}, err
	}
	if !validRegion(region) {
		return Server{}, ErrRegionNotFound
	}
	slug, err := fullNodeID(NodePrefix(region), node)
	if err != nil {
		return Server{}, err
	}
	o, hash, err := s.openShareCode(ctx, code)
	if err != nil {
		return Server{}, err
	}
	// lockScope's lock, as in nodeLine: the region is not removed meanwhile, and no two servers get one ID.
	err = s.database.InTxUnderSessionLock(ctx, scope.lockKey(), scopeLockSeed, func(ctx context.Context, tx *db.Tx) error {
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if err := lockSharer(findTx(ctx, tx), o); err != nil {
			return err
		}
		if err := lockServer(ctx, tx, o.server, o.by); errors.Is(err, ErrServerNotFound) {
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
		return s.useServer(ctx, tx, actor, scope, o.server, name, region, slug)
	})
	if err != nil {
		return Server{}, portTaken(err)
	}
	edgeset.DrainWakesLogged(ctx, s.database)
	return s.readServer(ctx, scope, o.server)
}

// useServer adds scope to those who have server id, called name, in region under the ID slug, under the server's and the scope's
// lock. ErrAlreadyShared changes nothing.
func (s *Service) useServer(ctx context.Context, tx *db.Tx, actor string, scope Scope, id, name, region, slug string) error {
	var added, known bool
	var here int
	if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(server_id=$1 AND scope_kind=$2 AND scope_id=$3),false),count(*)
 FROM paperboat.selfhost_server_scopes WHERE server_id=$1`, id, scope.Kind, scope.ID).Scan(&added, &here); err != nil {
		return err
	}
	if added {
		return ErrAlreadyShared
	}
	if here >= sharesPerServer {
		return &regionError{message: fmt.Sprintf("A node can serve at most %d workspaces.", sharesPerServer), base: ErrLimit}
	}
	if err := tx.QueryRow(ctx, `SELECT `+regionKnownSQL, scope.Kind, scope.ID, region).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrRegionNotFound
	}
	has, err := placeFor(findTx(ctx, tx), scope, id)
	if err != nil {
		return err
	}
	if err := serverIDFree(findTx(ctx, tx), scope, slug, ""); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug,name,runs_tunnels,runs_relay) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, id, scope.Kind, scope.ID, region, slug, name, has.tunnel, has.relay); err != nil {
		return err
	}
	for _, capability := range bothRoles {
		if _, err := settleRole(ctx, tx, id, capability, scope, has.runs(capability)); err != nil {
			return err
		}
	}
	return s.auditShare(ctx, tx, "server.shared_added", id, name, actor, scope, audit.Change{Field: "region", After: region})
}

// auditShare writes what actor did in scope about a server, in scope's own activity: the others see nothing of it.
func (s *Service) auditShare(ctx context.Context, tx *db.Tx, event, server, name, actor string, scope Scope, changes ...audit.Change) error {
	return audit.NewWriter(s.database).WriteTx(ctx, tx, shareEvent(event, server, name, actor, scope, changes...))
}

func shareEvent(event, server, name, actor string, scope Scope, changes ...audit.Change) audit.Event {
	actorType := audit.ActorUser
	if scope.Kind == "global" {
		actorType = audit.ActorAdmin
	}
	return audit.Event{ActorUserID: actor, ActorType: actorType, EventType: event, ResourceType: "selfhost_installation", ResourceID: server, // the kind whose activity goes to the scope in the metadata
		TargetName: name, Changes: changes, Metadata: map[string]any{"name": name, "scope_kind": scope.Kind, "scope_id": scope.ID}}
}

var bothRoles = []string{"tunnel", "relay"}

// changeShare runs change under the scope's lock, as a region's room is counted under it, and the server's, and settles the roles it returns for scope. The caller has authorized actor.
func (s *Service) changeShare(ctx context.Context, actor string, scope Scope, id string, change func(context.Context, *db.Tx) ([]string, error)) error {
	var drained []string
	err := s.database.InTxUnderSessionLock(ctx, scope.lockKey(), scopeLockSeed, func(ctx context.Context, tx *db.Tx) error {
		drained = nil // the transaction may be replayed
		if err := requireTeamManager(ctx, tx, actor, scope); err != nil {
			return err
		}
		if err := lockServer(ctx, tx, id, scope); err != nil {
			return err
		}
		roles, err := change(ctx, tx)
		if err != nil {
			return err
		}
		for _, capability := range roles {
			var here, on bool
			if err = tx.QueryRow(ctx, `SELECT count(*)>0,coalesce(bool_or(CASE $4::text WHEN 'tunnel' THEN runs_tunnels ELSE runs_relay END),false)
 FROM paperboat.selfhost_server_scopes WHERE server_id=$1 AND scope_kind=$2 AND scope_id=$3`, id, scope.Kind, scope.ID, capability).Scan(&here, &on); err != nil {
				return err
			}
			node, err := settleRole(ctx, tx, id, capability, scope, on)
			if err != nil {
				return err
			}
			if node != "" {
				drained = append(drained, node)
			}
			if !here { // unlike a switch turned off, nothing of scope's goes on until the drain ends, also when it began before
				if err = leaveRole(ctx, tx, id, capability, scope); err != nil {
					return err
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

// serverRunsTunnelsSQL and serverRunsRelaySQL are whether anyone who has the server aliased v needs that role of it.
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
	case scope.Kind == "global": // no workspace's pool follows a node for everyone
		return "", nil
	case on:
		return "", startUsing(ctx, tx, node, capability, scope)
	case wanted:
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
		if _, err := tx.Exec(ctx, `SELECT paperboat.selfhost_follow_region_v1($1,$2,$3)`, node, scope.Kind, scope.ID); err != nil {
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
		if scope.Kind == "global" {
			return nil
		}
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
