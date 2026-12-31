package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type Scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}
type Installation struct {
	InstallationID string `json:"installation_id"`
	NodeID         string `json:"node_id"`
	EndpointHost   string `json:"endpoint_host"`
	// Region is the region the owner named when enrolling the server (default "selfhost"); servers of one region
	// back each other up, and a workspace's pair names regions.
	Region     string `json:"region"`
	Name       string `json:"name"`
	Capability string `json:"capability"`
	Ready      bool   `json:"ready"`
	// Draining is whether the server's node is drained (taking no new work); DrainDeadline is when it leaves service
	// (absent while it is not draining). Ready is false while draining.
	Draining        bool       `json:"draining"`
	DrainDeadline   *time.Time `json:"drain_deadline,omitempty"`
	ScopeKind       string     `json:"scope_kind"`
	ScopeID         string     `json:"scope_id"`
	TrustNotice     string     `json:"trust_notice"`
	EnrollmentState string     `json:"enrollment_state"`
	// LastHeartbeat is when the server's node last reported in; absent before its first report.
	LastHeartbeat *time.Time `json:"last_heartbeat_at,omitempty"`
	// Version is the release the node last reported; empty before its first report.
	Version string `json:"version,omitempty"`
	// UpdateAvailable is a newer published release; UpdateRequired says why and how to update when Version is
	// below the update floor (both set by the HTTP layer from the release and the floor).
	UpdateAvailable string `json:"update_available,omitempty"`
	UpdateRequired  string `json:"update_required,omitempty"`
	// Update is the node's latest update request (pressed Update), absent when there never was one.
	Update *UpdateStatus `json:"update,omitempty"`
}
type Policy struct {
	Mode            string   `json:"mode"`
	InstallationIDs []string `json:"installation_ids"`
	// Members names the pool's servers in pool order, so a picker never shows a bare id (read only).
	Members []PoolMember `json:"members,omitempty"`
}

// PoolMember is one active server of a pool as a picker shows it.
type PoolMember struct {
	InstallationID string `json:"installation_id"`
	Name           string `json:"name"`
	EndpointHost   string `json:"endpoint_host"`
}

var ErrIncompatibleTopology = errors.New("self-hosted-only HTTP publications require a verified custom domain")

// authorizeScope is scopeRight for actor asking now: in a team that requires SSO they need its sign-in (teams.ErrSSORequired), and a
// suspended team changes nothing (teams.ErrSuspended). The scope is complete in both cases.
func (s *Service) authorizeScope(ctx context.Context, actor string, scope Scope, write, operator bool) (Scope, error) {
	scope, err := s.scopeRight(ctx, actor, scope, write, operator)
	if err != nil || scope.Kind != "team" || operator && !write {
		return scope, err
	}
	return scope, s.askTeam(ctx, actor, scope.ID, write)
}

// authorizeRemoval takes authorizeScope's answer for taking a server out: that a suspended team still may.
func authorizeRemoval(scope Scope, err error) (Scope, error) {
	if errors.Is(err, teams.ErrSuspended) {
		err = nil
	}
	return scope, err
}

// askTeam is what a team asks of a member who reads or changes what is the team's.
func (s *Service) askTeam(ctx context.Context, actor, team string, write bool) error {
	if err := s.database.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return teams.SSOGuardTx(ctx, tx, team, actor)
	}); err != nil || !write {
		return err
	}
	return s.refuseSuspended(ctx, Scope{Kind: "team", ID: team})
}

func (s *Service) refuseSuspended(ctx context.Context, scope Scope) error {
	if scope.Kind != "team" {
		return nil
	}
	var suspended bool
	err := s.database.SQL().QueryRowContext(ctx, `SELECT suspended FROM paperboat.teams WHERE team_id=$1`, scope.ID).Scan(&suspended)
	if err == nil && suspended {
		err = teams.ErrSuspended
	}
	return err
}

// scopeRight is what actor's place in the scope allows, whoever asks: a machine that joins with their install line, or a person with
// their share code, needs them to have the right and no sign-in of theirs.
func (s *Service) scopeRight(ctx context.Context, actor string, scope Scope, write, operator bool) (Scope, error) {
	if scope.Kind == "" {
		scope.Kind = "account"
	}
	if scope.Kind == "account" && scope.ID == "" {
		scope.ID = actor
	}
	if operator && !write && (scope.Kind == "account" || scope.Kind == "team") {
		return scope, nil // staff may look at a customer's own servers
	}
	switch scope.Kind {
	case "account":
		if scope.ID != actor || actor == "" {
			return scope, ErrUnauthorized
		}
	case "team":
		var allowed bool
		err := s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m USING(team_id) WHERE t.team_id=$1 AND t.deleted_at IS NULL AND m.account_id=$2 AND m.active AND (NOT $3 OR team_role_allows(CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END,'settings.manage')))`, scope.ID, actor, write).Scan(&allowed)
		if err != nil {
			return scope, err
		}
		if !allowed {
			return scope, ErrUnauthorized
		}
	case "global":
		if !operator {
			return scope, ErrUnauthorized
		}
		scope.ID = "global"
	default:
		return scope, ErrInvalid
	}
	return scope, nil
}
func (s *Service) List(ctx context.Context, actor string) ([]Installation, error) {
	return s.ListScoped(ctx, actor, Scope{}, false)
}
func (s *Service) ListScoped(ctx context.Context, actor string, scope Scope, operator bool) (out []Installation, returnErr error) {
	if scope.Kind != "" {
		var err error
		scope, err = s.authorizeScope(ctx, actor, scope, false, operator)
		if err != nil {
			return nil, err
		}
	}
	return s.list(ctx, actor, scope, operator)
}

// list is ListScoped for an authorized scope.
func (s *Service) list(ctx context.Context, actor string, scope Scope, operator bool) (out []Installation, returnErr error) {
	filtered := scope.Kind != ""
	rows, err := s.database.SQL().QueryContext(ctx, `SELECT i.id,i.node_id,n.endpoint_host,`+installationRegionSQL+`,`+installationNameSQL+` AS name,i.capability,`+installationWorkspaceSQL+`,i.claim_complete,`+installationReadySQL+`,n.last_heartbeat_at,`+installationDrainSQL+` FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id`+installationMineSQL+` WHERE `+installationListedSQL+` ORDER BY name,i.capability,i.id LIMIT 257`, operator, actor, filtered, scope.Kind, scope.ID)
	if err != nil {
		return nil, err
	}
	out = []Installation{}
	for rows.Next() {
		var i Installation
		var complete bool
		if err = rows.Scan(&i.InstallationID, &i.NodeID, &i.EndpointHost, &i.Region, &i.Name, &i.Capability, &i.ScopeKind, &i.ScopeID, &complete, &i.Ready, &i.LastHeartbeat, &i.Draining, &i.DrainDeadline); err != nil {
			return nil, withDatabaseCleanupFailure("list_installations", err, rows.Close())
		}
		i.EnrollmentState = "pending"
		if complete {
			i.EnrollmentState = "enrolled"
		}
		i.TrustNotice = "Native private traffic remains end-to-end encrypted."
		if i.Capability == "tunnel" {
			i.TrustNotice = "Browser HTTP TLS terminates on this node; origin TLS pass-through remains origin-terminated."
		}
		out = append(out, i)
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if err = withDatabaseCleanupFailure("list_installations", rowsErr, closeErr); err != nil {
		return nil, err
	}
	if len(out) > 256 {
		return nil, ErrLimit
	}
	return out, nil
}
func (s *Service) Pool(ctx context.Context, actor, capability string) (Policy, error) {
	return s.PoolScoped(ctx, actor, capability, Scope{})
}
func (s *Service) PoolScoped(ctx context.Context, actor, capability string, scope Scope) (Policy, error) {
	if capability == "tunnel" && scope.Kind == "" {
		if ws, ok := workspace.FromContext(ctx); ok && ws.TeamID != "" {
			scope = Scope{Kind: "team", ID: ws.TeamID}
		}
	}
	scope, err := s.authorizeScope(ctx, actor, scope, false, false)
	if err != nil {
		return Policy{}, err
	}
	if scope.Kind != "account" && (scope.Kind != "team" || capability != "tunnel") {
		return Policy{}, fmt.Errorf("%w: relay pools belong to Personal; browser edge pools belong to Personal or a Team", ErrInvalid)
	}
	if capability != "relay" && capability != "tunnel" {
		return Policy{}, ErrInvalid
	}
	out := Policy{Mode: "mixed", InstallationIDs: []string{}}
	if capability == "tunnel" {
		out.Mode = "managed-only"
	}
	var raw []byte
	err = s.database.SQL().QueryRowContext(ctx, `SELECT coalesce(p.mode,$4),array_to_json(CASE WHEN $3='relay' THEN ARRAY(`+ownRelaysSQL+` LIMIT 256) ELSE coalesce(p.installation_ids,'{}') END)
 FROM (VALUES(1)) one LEFT JOIN paperboat.selfhost_pool_policies p ON p.scope_kind=$1 AND p.scope_id=$2 AND p.capability=$3`, scope.Kind, scope.ID, capability, out.Mode).Scan(&out.Mode, &raw)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(raw, &out.InstallationIDs); err != nil {
		return out, err
	}
	out.Members, err = s.poolMembers(ctx, scope, out.InstallationIDs)
	return out, err
}

// ownRelaysSQL lists the relays that are the workspace's own to use ($1 kind, $2 id), as node_pool_eligible counts them.
const ownRelaysSQL = `SELECT i.id FROM paperboat.selfhost_installations i WHERE i.capability='relay' AND i.state='active' AND i.claim_complete
  AND i.scope_kind<>'global' AND paperboat.selfhost_node_usable_v1(i.id,$1,$2) ORDER BY i.id`

// poolMembers reads what scope calls the active servers of its pool (a pool holds at most sharesPerScope), in pool order.
func (s *Service) poolMembers(ctx context.Context, scope Scope, ids []string) ([]PoolMember, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, _ := json.Marshal(ids)
	rows, err := s.database.SQL().QueryContext(ctx, `SELECT i.id,coalesce(paperboat.node_name_v1(i.node_id,$2,$3),''),coalesce(n.endpoint_host,'')
FROM jsonb_array_elements_text($1::jsonb) WITH ORDINALITY AS wanted(id, position)
JOIN paperboat.selfhost_installations i ON i.id=wanted.id AND i.state='active'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
ORDER BY wanted.position`, string(raw), scope.Kind, scope.ID)
	if err != nil {
		return nil, err
	}
	var out []PoolMember
	for rows.Next() {
		var m PoolMember
		if err = rows.Scan(&m.InstallationID, &m.Name, &m.EndpointHost); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		out = append(out, m)
	}
	return out, errors.Join(rows.Err(), rows.Close())
}
func (s *Service) SetPool(ctx context.Context, actor, capability string, p Policy) (Policy, error) {
	return s.SetPoolScoped(ctx, actor, capability, p, Scope{})
}
func (s *Service) SetPoolScoped(ctx context.Context, actor, capability string, p Policy, scope Scope) (result Policy, returnErr error) {
	if capability == "tunnel" && scope.Kind == "" {
		if ws, ok := workspace.FromContext(ctx); ok && ws.TeamID != "" {
			scope = Scope{Kind: "team", ID: ws.TeamID}
		}
	}
	scope, err := s.authorizeScope(ctx, actor, scope, true, false)
	if err != nil {
		return p, err
	}
	if scope.Kind != "account" && (scope.Kind != "team" || capability != "tunnel") {
		return p, fmt.Errorf("%w: relay pools belong to Personal; browser edge pools belong to Personal or a Team", ErrInvalid)
	}
	validMode := p.Mode == "managed-only" || p.Mode == "self-hosted-only" || capability == "relay" && p.Mode == "mixed"
	// A relay pool is not told its relays: it is every one the account may use, also one added later.
	named := capability == "tunnel" && p.Mode == "self-hosted-only"
	if !validMode || len(p.InstallationIDs) > sharesPerScope || named != (len(p.InstallationIDs) > 0) {
		return p, ErrInvalid
	}
	if p.InstallationIDs == nil {
		p.InstallationIDs = []string{}
	}
	seen := map[string]bool{}
	for _, id := range p.InstallationIDs {
		if id == "" || seen[id] {
			return p, ErrInvalid
		}
		seen[id] = true
	}
	flipped := false
	err = s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var oldMode string
		var old []string
		if err := tx.QueryRow(ctx, `SELECT mode,installation_ids FROM paperboat.selfhost_pool_policies WHERE scope_kind=$1 AND scope_id=$2 AND capability=$3`, scope.Kind, scope.ID, capability).Scan(&oldMode, &old); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if flipped, err = s.storePool(ctx, tx, actor, capability, p, scope); err != nil {
			return err
		}
		was, err := serverNames(ctx, tx, old)
		if err != nil {
			return err
		}
		is, err := serverNames(ctx, tx, p.InstallationIDs)
		if err != nil {
			return err
		}
		return recordRouting(ctx, tx, actor, "server.pool_changed", scope,
			audit.Change{Field: capability + "_mode", Before: oldMode, After: p.Mode}, audit.Change{Field: capability + "_servers", Before: was, After: is})
	})
	if err != nil {
		return p, portTaken(err) // refused at the commit
	}
	// The pool is stored; a failed wake-up leaves machines to see the new edges when their attachment next refreshes.
	if flipped {
		edgeset.DrainWakesLogged(ctx, s.database)
	}
	return p, nil
}

// storePool writes one pool policy. For a browser edge pool that changes the workspace's edge mode it refuses
// while anything runs on the old edges and points the workspace's domains at the new ones (flipped reports it).
func (s *Service) storePool(ctx context.Context, tx *db.Tx, actor, capability string, p Policy, scope Scope) (flipped bool, err error) {
	if err = requireTeamManager(ctx, tx, actor, scope); err != nil {
		return false, err
	}
	var team any
	if scope.Kind == "team" {
		team = scope.ID
	}
	if capability == "tunnel" {
		// Serialize policy writes and refuse implicit migration of live publications.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('browser-edge-policy:'||$1||':'||$2,0))`, scope.Kind, scope.ID); err != nil {
			return false, err
		}
		var mode string
		if err = tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)`, actor, team).Scan(&mode); err != nil {
			return false, err
		}
		if flipped = mode != p.Mode; flipped {
			if err = refuseLiveEdgeChange(ctx, tx, actor, team); err != nil {
				return false, err
			}
		}
	}
	var count int
	err = tx.QueryRow(ctx, `SELECT count(*) FROM paperboat.selfhost_installations WHERE id=ANY($1::text[]) AND state='active' AND claim_complete AND scope_kind<>'global' AND capability=$2 AND paperboat.selfhost_node_usable_v1(id,$3,$4)`, p.InstallationIDs, capability, scope.Kind, scope.ID).Scan(&count)
	if err != nil {
		return false, err
	}
	if count != len(p.InstallationIDs) {
		return false, ErrUnauthorized
	}
	if capability == "relay" {
		if p.Mode == "self-hosted-only" {
			var any bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(`+ownRelaysSQL+`)`, scope.Kind, scope.ID).Scan(&any); err != nil {
				return false, err
			}
			if !any {
				return false, fmt.Errorf("%w: the account has no relay of its own", ErrInvalid)
			}
		}
		if err = handOverRelays(ctx, tx, scope.ID, p); err != nil {
			return false, err
		}
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES($1,$2,$3,$4,$5::text[]) ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET mode=excluded.mode,installation_ids=excluded.installation_ids`, scope.Kind, scope.ID, capability, p.Mode, p.InstallationIDs)
	}
	if err != nil {
		return false, err
	}
	if flipped {
		// The stored pair follows the mode at once (a pair change stores it too), not at some later reconcile, and
		// before the domains are repointed: resolving the new edges goes through the stored pair.
		ws := edgeset.Scope{Kind: scope.Kind, ID: scope.ID, Account: actor}
		if _, err = edgeset.ReconcileScope(ctx, tx, ws, nil, time.Now().UTC()); err != nil {
			return false, err
		}
		// A flip wakes the machines even when the pair stays (no edge of the new mode yet).
		if err = edgeset.EnqueueWake(ctx, tx, ws); err != nil {
			return false, err
		}
		if err = requireAddressableEdges(ctx, tx, actor, team); err != nil {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, revokeIneligibleSQL, scope.Kind, scope.ID)
	return flipped, err
}

// requireTeamManager is the team write check of a pool or pair change; a personal workspace needs none.
func requireTeamManager(ctx context.Context, tx *db.Tx, actor string, scope Scope) error {
	if scope.Kind != "team" {
		return nil
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m USING(team_id) WHERE t.team_id=$1 AND t.deleted_at IS NULL AND m.account_id=$2 AND m.active
 AND team_role_allows(CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END,'settings.manage'))`, scope.ID, actor).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrUnauthorized
	}
	return nil
}

// revokeIneligibleSQL makes the scope's peers fetch their network configuration again, which names the pool's relays.
// It fences like every other writer (floor = config_generation+1, config_generation bumped with it; greatest() also
// covers a floor already above config): every grant held is
// cut, so re-adding a relay cannot lower the floor back under a grant, and the next answer is signed above it.
const revokeIneligibleSQL = `UPDATE paperboat.peer_network_identities SET relay_revocation_generation=greatest(config_generation,relay_revocation_generation)+1,
 config_generation=greatest(config_generation,relay_revocation_generation)+1,updated_at=now() WHERE paperboat.selfhost_scope_visible($1,$2,user_id)`

func revokeIneligible(ctx context.Context, tx *sql.Tx, scope Scope) error {
	_, err := tx.ExecContext(ctx, revokeIneligibleSQL, scope.Kind, scope.ID)
	return err
}
func (s *Service) RemoveScoped(ctx context.Context, actor, id string, operator bool) error {
	var scope Scope
	err := s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id FROM paperboat.selfhost_installations WHERE id=$1`, id).Scan(&scope.Kind, &scope.ID)
	if err != nil {
		return err
	}
	if _, err = authorizeRemoval(s.authorizeScope(ctx, actor, scope, true, operator)); err != nil {
		return err
	}
	return s.remove(ctx, id, actor, scope)
}

const installationRemovedEvent = "server.removed"

// auditServer writes what actor did in scope to installation id, with the names and the addresses it has now: the
// rows are hard-deleted later (retention requires the removal's event).
func auditServer(ctx context.Context, tx *sql.Tx, event, id, actor string, scope Scope, changes ...audit.Change) error {
	var node, name, capability, host, addresses string
	if err := tx.QueryRowContext(ctx, `SELECT i.node_id,coalesce(paperboat.node_name_v1(i.node_id,$2,$3),i.node_id),i.capability,n.endpoint_host,coalesce(to_jsonb(i.endpoint_addresses),'[]'::jsonb)::text
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.id=$1`, id, scope.Kind, scope.ID).Scan(&node, &name, &capability, &host, &addresses); err != nil {
		return err
	}
	actorType := audit.ActorUser
	if scope.Kind == "global" {
		actorType = audit.ActorAdmin
	}
	if actor == "" { // a main machine sets up its own node
		actorType = audit.ActorSystem
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType, EventType: event, ResourceType: "selfhost_installation", ResourceID: id, TargetName: name, Changes: changes,
		Metadata: map[string]any{"node_id": node, "name": name, "capability": capability, "scope_kind": scope.Kind, "scope_id": scope.ID, "endpoint_host": host, "dns_addresses": json.RawMessage(addresses)}})
}

func (s *Service) remove(ctx context.Context, id, actor string, authorizedScope Scope) (returnErr error) {
	tx, err := s.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { returnErr = withTransactionRollbackFailure("remove_installation", returnErr, tx.Rollback()) }()
	if err = lockTeamWrite(findSQL(ctx, tx), actor, authorizedScope); err != nil {
		return err
	}
	if err = removeTx(ctx, tx, id, actor, authorizedScope); err != nil {
		return err
	}
	return portTaken(tx.Commit())
}

// removeTx removes installation id inside tx: the caller has authorized authorizedScope and holds its write lock.
func removeTx(ctx context.Context, tx *sql.Tx, id, actor string, authorizedScope Scope) (err error) {
	var node string
	var scope Scope
	err = tx.QueryRowContext(ctx, `UPDATE paperboat.selfhost_installations SET state='removed',claim_complete=false WHERE id=$1 RETURNING node_id,scope_kind,scope_id`, id).Scan(&node, &scope.Kind, &scope.ID)
	if err != nil {
		return err
	}
	// The removal is audited by id with the names it had, before anything can hard-delete the rows (retention requires
	// this event), so history keeps who removed which node, its DNS name and the addresses withdrawn.
	if err = auditServer(ctx, tx, installationRemovedEvent, id, actor, scope); err != nil {
		return err
	}
	// Removing a pairing withdraws only its scope. Retire the physical node
	// and its signing keys only when no active installation still owns it.
	{
		result, retireErr := tx.ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false,allowed_account_ids='{}',drain_deadline=now(),registry_expires_at=now(),node_generation=node_generation+1 WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active')`, node)
		if retireErr != nil {
			return retireErr
		}
		changed, retireErr := result.RowsAffected()
		if retireErr != nil {
			return retireErr
		}
		if changed > 0 {
			if _, err = tx.ExecContext(ctx, `UPDATE paperboat.control_usage_verification_keys SET revoked_at=coalesce(revoked_at,$2) WHERE edge_node_id=$1`, node, time.Now()); err != nil {
				return err
			}
		}
	}
	// A removed server leaves the pool of the workspace it served.
	if _, err = tx.ExecContext(ctx, syncTunnelPoolSQL, scope.Kind, scope.ID, sharesPerScope); err != nil {
		return err
	}
	return revokeIneligible(ctx, tx, scope)
}

// lockMaker keeps whoever made the install line active until the node is stored, and an admin when the node is for everyone.
func lockMaker(find finder, j *joining) error {
	query := `SELECT 1 FROM paperboat.users WHERE id=$1 AND status='active' FOR SHARE`
	if j.global() {
		query = `SELECT 1 FROM paperboat.operator_accounts WHERE id=$1 AND status='active' AND role='admin' FOR SHARE`
	}
	err := find(query, j.maker)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}

// lockTeamWrite keeps actor a manager of the team until the transaction ends.
func lockTeamWrite(find finder, actor string, scope Scope) error {
	if scope.Kind != "team" {
		return nil
	}
	err := find(`SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m USING(team_id) WHERE t.team_id=$1 AND m.account_id=$2 AND m.active AND t.deleted_at IS NULL
 AND (m.role='admin' OR t.owner_account=$2) FOR SHARE OF t,m`, scope.ID, actor)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	return err
}
