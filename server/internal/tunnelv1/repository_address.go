package tunnelv1

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// AddressCheck is CheckAddress's answer: Host is the label under the tunnel's base domain, Current that the tunnel
// already has it, Free that no resource other than the tunnel holds it and no active operator block names it.
type AddressCheck struct {
	Host    string
	Current bool
	Free    bool
	// Fixed: the tunnel has no managed name to change. Its workspace serves its tunnels on its own edges and domains, or it
	// has public TCP and UDP ports only, whose address is <region>.<base>:<port>.
	Fixed bool
}

// portsOnlySQL reports whether tunnel t has public TCP or UDP ports and nothing at its managed name.
const portsOnlySQL = `(SELECT bool_and(r.protocol IN ('tcp','udp')) IS TRUE FROM paperboat.tunnel_routes r WHERE r.tunnel_id=t.id AND r.deleted_at IS NULL)`

// ownReleased are the names the workspace itself just gave up ($1 account, $2 team or NULL). Its own edges' stale routes harm
// nobody else, so it may take one back at once; others wait out the hold.
const ownReleased = `SELECT h.hostname FROM paperboat.tunnel_address_holds h JOIN paperboat.tunnels gone ON gone.id=h.tunnel_id
 WHERE h.kind='released' AND gone.owner_team_id IS NOT DISTINCT FROM $2::text AND ($2::text IS NOT NULL OR gone.account_id=$1::text)`

// takeBackNameTx ends the workspace's own hold on host. Whoever then claims the name first has it: the primary key of
// managed_hostnames tells two at once apart.
func takeBackNameTx(ctx context.Context, tx *db.Tx, account string, team sql.NullString, host string) error {
	_, err := tx.Exec(ctx, `DELETE FROM paperboat.tunnel_address_holds WHERE hostname=$3 AND hostname IN (`+ownReleased+`)`, account, team, host)
	return translate(err)
}

// releaseUnusedNamesTx gives up the names of the tunnel that no route has any more; its own address stays.
func releaseUnusedNamesTx(ctx context.Context, tx *db.Tx, tunnelID string) error {
	_, err := tx.Exec(ctx, `SELECT paperboat.release_tunnel_names($1)`, tunnelID)
	return translate(err)
}

// NameGoneError refuses to extend an expired tunnel when somebody else has one of its names by now. Host is empty for the tunnel's
// own address.
type NameGoneError struct{ Host string }

func (e NameGoneError) Error() string {
	name := "this name"
	if e.Host != "" {
		name = e.Host
	}
	return "Someone else uses " + name + " now. Create a new tunnel."
}
func (NameGoneError) Unwrap() error { return ErrSubdomainTaken }

// takeBackNamesTx gives an expired tunnel that is extended its names again, all of them or none; they count toward the names cap
// like new ones. The claim is the primary key of managed_hostnames, so of two at once one wins.
func takeBackNamesTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel) error {
	own := strings.TrimPrefix(tunnel.StableEndpoint, "https://")
	rows, err := tx.Query(ctx, `SELECT $2::text UNION SELECT match_hostname FROM paperboat.tunnel_routes
 WHERE tunnel_id=$1 AND deleted_at IS NULL AND match_type='managed' AND match_hostname IS NOT NULL ORDER BY 1`, tunnel.ID, own)
	if err != nil {
		return translate(err)
	}
	hosts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return translate(err)
	}
	if err := planlimits.CheckNamesTx(ctx, tx, planlimits.Scope{Account: tunnel.AccountID, Team: tunnel.OwnerTeamID.String}, len(hosts)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		return translate(err)
	}
	for _, host := range hosts {
		if err := takeBackNameTx(ctx, tx, tunnel.AccountID, tunnel.OwnerTeamID, host); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT paperboat.claim_managed_hostname($1,'tunnel',$2)`, host, tunnel.ID)
		if err = translate(err); errors.Is(err, ErrEndpointConflict) {
			if host == own {
				host = ""
			}
			return NameGoneError{Host: host}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckAddress reads the stored (unmasked) endpoint. A tunnel's hostnames are reserved in managed_hostnames until
// it is deleted or expired, so this covers tunnels, temporary tunnels and machine hostnames alike; a name another
// tunnel is moving to or just left (tunnel_address_holds) is not free either, nor is a region's name: DNS has names under it.
func (r *SQLRepository) CheckAddress(ctx context.Context, accountID, tunnelID, label string) (AddressCheck, error) {
	var check AddressCheck
	err := r.db.Pool().QueryRow(ctx, `SELECT h.host, h.host=substring(t.stable_endpoint from 9),
 NOT EXISTS(SELECT 1 FROM paperboat.managed_hostnames WHERE hostname=h.host AND NOT (resource_kind='tunnel' AND resource_id=t.id AND h.host=substring(t.stable_endpoint from 9)))
 AND NOT EXISTS(SELECT 1 FROM paperboat.publication_blocks WHERE hostname=h.host AND blocked)
 AND NOT paperboat.tunnel_region_label_reserved_v1($3)
 AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_address_holds WHERE hostname=h.host AND (kind='incoming' OR (until>now() AND tunnel_id<>t.id
  AND NOT (kind='released' AND EXISTS(SELECT 1 FROM paperboat.tunnels gone WHERE gone.id=tunnel_id AND gone.owner_team_id IS NOT DISTINCT FROM t.owner_team_id
   AND (t.owner_team_id IS NOT NULL OR gone.account_id=t.account_id)))))),
 paperboat.workspace_edge_mode(t.account_id,paperboat.publication_workspace_team('tunnel',t.id))='self-hosted-only' OR `+portsOnlySQL+`
FROM paperboat.tunnels t, LATERAL (SELECT $3::text||substring(t.stable_endpoint from position('.' in t.stable_endpoint)) AS host) h
WHERE t.id=$2 AND t.account_id=$1`, accountID, tunnelID, label).Scan(&check.Host, &check.Current, &check.Free, &check.Fixed)
	return check, translate(err)
}

// newAddressSQL answers whether the workspace ($1 account, $2 team or NULL) has no managed addresses, and whether host $3 is
// held by any resource or move, in its cooldown, blocked by an operator, or a region's name.
const newAddressSQL = `SELECT paperboat.workspace_edge_mode($1,$2)='self-hosted-only',
 EXISTS(SELECT 1 FROM paperboat.managed_hostnames WHERE hostname=$3) OR EXISTS(SELECT 1 FROM paperboat.publication_blocks WHERE hostname=$3 AND blocked)
 OR EXISTS(SELECT 1 FROM paperboat.tunnel_address_holds WHERE hostname=$3 AND (kind='incoming' OR until>now()) AND hostname NOT IN (` + ownReleased + `))
 OR paperboat.tunnel_region_label_reserved_v1(split_part($3,'.',1))`

// CheckNewAddress is CheckAddress for a tunnel that does not exist yet, in the selected workspace.
func (r *SQLRepository) CheckNewAddress(ctx context.Context, accountID, host string) (AddressCheck, error) {
	ws, _ := workspace.FromContext(ctx)
	check := AddressCheck{Host: host}
	var taken bool
	err := r.db.Pool().QueryRow(ctx, newAddressSQL, accountID, nullableString(ws.TeamID), host).Scan(&check.Fixed, &taken)
	check.Free = !taken
	return check, translate(err)
}

// checkChosenAddressTx refuses a typed address the new tunnel cannot have. Two creations of one name at the same time are
// told apart by the claim of the hostname itself (claim_managed_hostname).
func checkChosenAddressTx(ctx context.Context, tx *db.Tx, accountID, teamID, endpoint string) error {
	host := strings.TrimPrefix(endpoint, "https://")
	var selfHosted, taken bool
	if err := tx.QueryRow(ctx, newAddressSQL, accountID, nullableString(teamID), host).Scan(&selfHosted, &taken); err != nil {
		return translate(err)
	}
	if selfHosted {
		return ErrAddressUnavailable
	}
	if taken {
		return ErrSubdomainTaken
	}
	return takeBackNameTx(ctx, tx, accountID, nullableString(teamID), host)
}

// AddressPolicy bounds an address change (configuration: tunnel.address_move_timeout, tunnel.address_cooldown).
type AddressPolicy struct {
	// MoveTimeout is how long the edges get to serve the new name next to the old one before the change is undone.
	MoveTimeout time.Duration
	// Cooldown is how long the old name stays reserved to the tunnel after it stops serving it.
	Cooldown time.Duration
}

func (p AddressPolicy) valid() bool { return p.MoveTimeout > 0 && p.Cooldown > 0 }

// startAddressMoveTx begins moving the tunnel (already updated to its new generation) to newHost, make before
// break. The new name is claimed in tunnel_address_holds (primary key: unique across accounts; managed_hostnames
// still names the old one) and, when edges serve the tunnel, its managed HTTP routes get a new revision: the edge
// snapshot lists the claimed name as a second name of each route (ListTunnelEdgeRouteAssignmentsForNodeV1), so
// the old and the new address serve together. SettleAddressMoves finishes the move once every live edge serves
// both. With nothing serving there is nothing to keep up, and the move finishes here. An operator-blocked address
// cannot move, or a rename would shed the block.
func startAddressMoveTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel, newHost, actorID, operationID string, policy AddressPolicy, now time.Time) (dbsqlc.Tunnel, bool, error) {
	if !policy.valid() {
		return tunnel, false, fmt.Errorf("%w: the address policy is not configured", ErrInvalidInput)
	}
	// The same lock every tunnel route write takes (lock_shared_443_names_v1): the claim below and a concurrent
	// move that finishes onto the same name see each other.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		return tunnel, false, translate(err)
	}
	oldHost := strings.TrimPrefix(tunnel.StableEndpoint, "https://")
	if err := takeBackNameTx(ctx, tx, tunnel.AccountID, tunnel.OwnerTeamID, newHost); err != nil {
		return tunnel, false, err
	}
	var blocked, newBlocked, pending, inManagedNames bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.publication_blocks WHERE hostname=$1 AND blocked),
 EXISTS(SELECT 1 FROM paperboat.publication_blocks WHERE hostname=$2 AND blocked),
 EXISTS(SELECT 1 FROM paperboat.tunnel_address_holds WHERE tunnel_id=$3 AND kind='incoming'),
 EXISTS(SELECT 1 FROM paperboat.managed_hostnames WHERE hostname=$2) OR paperboat.tunnel_region_label_reserved_v1(split_part($2,'.',1))`, oldHost, newHost, tunnel.ID).Scan(&blocked, &newBlocked, &pending, &inManagedNames); err != nil {
		return tunnel, false, translate(err)
	}
	switch {
	case blocked:
		return tunnel, false, ErrAddressBlocked
	case pending:
		return tunnel, false, ErrAddressChangePending
	case newBlocked || inManagedNames:
		return tunnel, false, ErrSubdomainTaken
	}
	// A hold of another tunnel blocks the claim: a move in progress to the name is never taken over, not even one past
	// its deadline (SettleAddressMoves undoes it and fails its operation first, so no operation can report a change
	// that did not happen), and a cooldown only once it has ended. The tunnel's own holds (it may take its old name
	// back) are replaced; created_at keeps when its cooldown began (dropMoveHoldTx).
	claimed, err := tx.Exec(ctx, `INSERT INTO paperboat.tunnel_address_holds(hostname,tunnel_id,operation_id,kind,until,created_at) VALUES($1,$2,$5,'incoming',$3,$4)
ON CONFLICT(hostname) DO UPDATE SET tunnel_id=EXCLUDED.tunnel_id,operation_id=EXCLUDED.operation_id,kind='incoming',until=EXCLUDED.until,
 created_at=CASE WHEN paperboat.tunnel_address_holds.tunnel_id=EXCLUDED.tunnel_id THEN paperboat.tunnel_address_holds.created_at ELSE $4 END
WHERE paperboat.tunnel_address_holds.tunnel_id=EXCLUDED.tunnel_id
 OR (paperboat.tunnel_address_holds.kind<>'incoming' AND paperboat.tunnel_address_holds.until<=$4)`, newHost, tunnel.ID, now.Add(policy.MoveTimeout), now, operationID)
	if err != nil {
		return tunnel, false, translate(err)
	}
	if claimed.RowsAffected() != 1 {
		return tunnel, false, ErrSubdomainTaken
	}
	var serving bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_routes tr JOIN paperboat.endpoint_routes er ON er.tunnel_route_id=tr.id
 JOIN paperboat.endpoint_edge_assignments x ON x.route_id=er.id AND x.desired='active'
 WHERE tr.tunnel_id=$1 AND tr.protocol='http' AND tr.match_type='managed' AND tr.match_hostname=$2 AND tr.desired_state='active' AND tr.deleted_at IS NULL)`,
		tunnel.ID, oldHost).Scan(&serving); err != nil {
		return tunnel, false, translate(err)
	}
	if !serving {
		tunnel, err = finishAddressMoveTx(ctx, tx, tunnel, newHost, actorID, policy, now)
		return tunnel, false, err
	}
	if err := touchAddressRoutesTx(ctx, tx, tunnel.ID, oldHost, actorID, now); err != nil {
		return tunnel, false, err
	}
	return tunnel, true, nil
}

// touchAddressRoutesTx gives the tunnel's managed HTTP routes at host a new revision, so every edge fetches and
// confirms a snapshot that has (or no longer has) the move's second name.
func touchAddressRoutesTx(ctx context.Context, tx *db.Tx, tunnelID, host, actorID string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_routes SET generation=generation+1, updated_at=$3, updated_by_actor_id=$4
WHERE tunnel_id=$1 AND protocol='http' AND match_type='managed' AND match_hostname=$2 AND desired_state='active' AND deleted_at IS NULL`, tunnelID, host, now, actorID)
	return translate(err)
}

// finishAddressMoveTx points the tunnel (already at its new generation) at newHost: the hostname reservation, the
// stable endpoint, and the routes' match hostname with a new route generation (so the engine mirror, the edges and
// usage accounting see a new revision). managed_hostnames' primary key makes the claim atomic across all accounts.
// The old name stays reserved to the tunnel for the cooldown (zrok, headscale and frp release at once; a visitor
// with the old link must not land on another account's tunnel meanwhile).
func finishAddressMoveTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel, newHost, actorID string, policy AddressPolicy, now time.Time) (dbsqlc.Tunnel, error) {
	oldHost := strings.TrimPrefix(tunnel.StableEndpoint, "https://")
	var blocked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.publication_blocks WHERE hostname IN ($1,$2) AND blocked)`, newHost, oldHost).Scan(&blocked); err != nil {
		return tunnel, translate(err)
	}
	if blocked {
		return tunnel, ErrAddressBlocked // an operator blocked either name while the move was in progress
	}
	moved, err := tx.Exec(ctx, `UPDATE paperboat.managed_hostnames SET hostname=$2 WHERE hostname=$1 AND resource_kind='tunnel' AND resource_id=$3`, oldHost, newHost, tunnel.ID)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return tunnel, ErrSubdomainTaken
		}
		return tunnel, translate(err)
	}
	if moved.RowsAffected() != 1 {
		return tunnel, ErrConflict
	}
	if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnels SET stable_endpoint='https://'||$2 WHERE id=$1`, tunnel.ID, newHost); err != nil {
		if errors.Is(translate(err), ErrEndpointConflict) {
			return tunnel, ErrSubdomainTaken
		}
		return tunnel, translate(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_routes SET match_hostname=$3, generation=generation+1, updated_at=$4, updated_by_actor_id=$5
WHERE tunnel_id=$1 AND match_hostname=$2 AND deleted_at IS NULL`, tunnel.ID, oldHost, newHost, now, actorID); err != nil {
		return tunnel, translate(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.tunnel_address_holds WHERE hostname=$1 AND tunnel_id=$2 AND kind='incoming'`, newHost, tunnel.ID); err != nil {
		return tunnel, translate(err)
	}
	retired, err := tx.Exec(ctx, `INSERT INTO paperboat.tunnel_address_holds(hostname,tunnel_id,kind,until,created_at) VALUES($1,$2,'retired',$3,$4)
ON CONFLICT(hostname) DO UPDATE SET tunnel_id=EXCLUDED.tunnel_id,operation_id=NULL,kind='retired',until=EXCLUDED.until,created_at=$4
WHERE paperboat.tunnel_address_holds.tunnel_id=EXCLUDED.tunnel_id OR paperboat.tunnel_address_holds.until<=$4`, oldHost, tunnel.ID, now.Add(policy.Cooldown), now)
	if err != nil {
		return tunnel, translate(err)
	}
	if retired.RowsAffected() != 1 {
		return tunnel, ErrConflict // another tunnel holds the old name: moving off it without its cooldown would hand it over
	}
	tunnel.StableEndpoint = "https://" + newHost
	return tunnel, nil
}

// AddressSettleRecord is one pass of SettleAddressMoves.
type AddressSettleRecord struct {
	Now           time.Time
	Limit         int
	Policy        AddressPolicy
	ActorID       string
	ActorType     string
	RequestID     string
	CorrelationID string
	NewID         func(prefix string) (string, error)
}

// SettleAddressMoves finishes the address moves whose new name every live edge now serves next to the old one, and
// undoes the ones that did not get there in time (or whose tunnel is gone): the old name stops serving and is
// held for the cooldown, or the new name is dropped and the tunnel's operation fails. It also forgets expired
// cooldowns. One move failing does not hold back the others.
func (r *SQLRepository) SettleAddressMoves(ctx context.Context, input AddressSettleRecord) error {
	if input.Now.IsZero() {
		input.Now = r.now().UTC()
	}
	if input.Limit < 1 || input.Limit > 200 || !input.Policy.valid() || strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	if input.NewID == nil {
		input.NewID = randomID
	}
	rows, err := r.db.Pool().Query(ctx, `SELECT hostname FROM paperboat.tunnel_address_holds WHERE kind='incoming' ORDER BY until LIMIT $1`, input.Limit)
	if err != nil {
		return translate(err)
	}
	var hosts []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			rows.Close()
			return err
		}
		hosts = append(hosts, host)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var failures error
	for _, host := range hosts {
		failures = errors.Join(failures, r.settleAddressMove(ctx, host, input))
	}
	if _, err := r.db.Pool().Exec(ctx, `DELETE FROM paperboat.tunnel_address_holds WHERE hostname IN
(SELECT h.hostname FROM paperboat.tunnel_address_holds h WHERE (h.kind<>'incoming' AND h.until<$1)
 OR NOT EXISTS(SELECT 1 FROM paperboat.tunnels t WHERE t.id=h.tunnel_id) LIMIT 100)`, input.Now); err != nil {
		failures = errors.Join(failures, translate(err))
	}
	return failures
}

func (r *SQLRepository) settleAddressMove(ctx context.Context, newHost string, input AddressSettleRecord) error {
	machine, err := r.addressMachine(ctx, newHost)
	if err != nil {
		return err
	}
	err = r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
		return settleAddressMoveTx(ctx, tx, newHost, input, "")
	})
	if reason := undoReason(err); reason != "" {
		// The new name cannot be taken any more (blocked, or claimed by another resource meanwhile): undo the move.
		err = r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
			return settleAddressMoveTx(ctx, tx, newHost, input, reason)
		})
	}
	return translate(err)
}

// The error codes of an undone move's operation (the console shows them next to the address).
const (
	moveNotReady = "tunnel_address_not_ready" // the edges did not serve the new name before the deadline
	moveTaken    = "subdomain_taken"
	moveBlocked  = "address_blocked"
	movePaused   = "tunnel_paused"
	moveDeleted  = "tunnel_deleted"
)

func undoReason(err error) string {
	switch {
	case errors.Is(err, ErrAddressBlocked):
		return moveBlocked
	case errors.Is(err, ErrSubdomainTaken), errors.Is(err, ErrConflict):
		return moveTaken
	}
	return ""
}

// dropMoveHoldTx drops an undone move's claim. A name the tunnel was taking back goes back to the cooldown it was in: its
// hold is older than the move (which began MoveTimeout before its deadline).
func dropMoveHoldTx(ctx context.Context, tx *db.Tx, host, tunnelID string, input AddressSettleRecord) error {
	if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_address_holds SET kind='retired',operation_id=NULL,until=created_at+make_interval(secs=>$3)
WHERE hostname=$1 AND tunnel_id=$2 AND kind='incoming' AND created_at<until-make_interval(secs=>$4) AND created_at+make_interval(secs=>$3)>$5`,
		host, tunnelID, input.Policy.Cooldown.Seconds(), input.Policy.MoveTimeout.Seconds(), input.Now); err != nil {
		return translate(err)
	}
	_, err := tx.Exec(ctx, `DELETE FROM paperboat.tunnel_address_holds WHERE hostname=$1 AND tunnel_id=$2 AND kind='incoming'`, host, tunnelID)
	return translate(err)
}

func settleAddressMoveTx(ctx context.Context, tx *db.Tx, newHost string, input AddressSettleRecord, undoCode string) error {
	if err := authorizeTunnelManagementTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		return translate(err)
	}
	var tunnelID, accountID, operationID string
	var until time.Time
	err := tx.QueryRow(ctx, `SELECT h.tunnel_id,t.account_id,coalesce(h.operation_id,''),h.until FROM paperboat.tunnel_address_holds h JOIN paperboat.tunnels t ON t.id=h.tunnel_id
WHERE h.hostname=$1 AND h.kind='incoming' FOR UPDATE OF h SKIP LOCKED`, newHost).Scan(&tunnelID, &accountID, &operationID, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // settled by another pass, or the tunnel row is gone
	}
	if err != nil {
		return translate(err)
	}
	queries := tx.Queries()
	tunnel, err := queries.GetTunnel(ctx, dbsqlc.GetTunnelParams{ID: tunnelID, AccountID: accountID})
	if err != nil {
		return translate(err)
	}
	oldHost := strings.TrimPrefix(tunnel.StableEndpoint, "https://")
	failOperation := func(code string) error {
		_, err := tx.Exec(ctx, `UPDATE paperboat.operations SET state='failed',phase='failed',progress=100,retrying=false,next_retry_at=NULL,error_code=$3,result_reference=$4,completed_at=$2,updated_at=$2
WHERE id=$1 AND state IN ('pending','running')`, operationID, input.Now, code, newHost)
		return translate(err)
	}
	if tunnel.DesiredState == DesiredDeleted {
		// Nothing serves the tunnel any more; the move is moot.
		if err := dropMoveHoldTx(ctx, tx, newHost, tunnelID, input); err != nil {
			return err
		}
		return failOperation(moveDeleted)
	}
	if tunnel.DesiredState != DesiredActive && undoCode == "" {
		undoCode = movePaused // a paused tunnel has no edge to confirm the new name: undo now instead of waiting out the timeout
	}
	ready := false
	if undoCode == "" {
		if err := tx.QueryRow(ctx, `SELECT coalesce(bool_and(paperboat.endpoint_route_ready(er.id,$3,true)),false)
FROM paperboat.tunnel_routes tr JOIN paperboat.endpoint_routes er ON er.tunnel_route_id=tr.id
WHERE tr.tunnel_id=$1 AND tr.protocol='http' AND tr.match_type='managed' AND tr.match_hostname=$2 AND tr.desired_state='active' AND tr.deleted_at IS NULL`,
			tunnelID, oldHost, input.Now).Scan(&ready); err != nil {
			return translate(err)
		}
	}
	if !ready && undoCode == "" && input.Now.Before(until) {
		return nil
	}
	tunnel, err = queries.BumpTunnelGenerationForResourceV1(ctx, dbsqlc.BumpTunnelGenerationForResourceV1Params{TunnelID: tunnelID, AccountID: accountID, Now: input.Now})
	if err != nil {
		return translate(err)
	}
	eventType, outcome, metadata := "tunnel.address_changed", "changed", map[string]any{"previous_hostname": oldHost, "hostname": newHost}
	if ready {
		if tunnel, err = finishAddressMoveTx(ctx, tx, tunnel, newHost, input.ActorID, input.Policy, input.Now); err != nil {
			return err
		}
	} else {
		eventType, outcome = "tunnel.address_change_failed", "unchanged"
		if err := dropMoveHoldTx(ctx, tx, newHost, tunnelID, input); err != nil {
			return err
		}
		if err := touchAddressRoutesTx(ctx, tx, tunnelID, oldHost, input.ActorID, input.Now); err != nil {
			return err
		}
		if undoCode == "" {
			undoCode = moveNotReady
		}
		if err := failOperation(undoCode); err != nil {
			return err
		}
	}
	if err := createResourceConfigGeneration(ctx, queries, tunnel, input.ActorID, input.Now); err != nil {
		return err
	}
	if err := syncEngine(ctx, tx, tunnel); err != nil {
		return err
	}
	auditID, err := input.NewID("event")
	if err != nil {
		return err
	}
	metadata["generation"] = tunnel.Generation
	return insertAudit(ctx, queries, auditID, accountID, input.ActorID, input.ActorType, eventType, "update", outcome, tunnelID, "", input.RequestID, input.CorrelationID, "", input.Now, metadata)
}

// ViewFacts reads, in one statement, what the views of the account's tunnels need beyond the tunnel rows.
//
// AddressChanges is the address change in progress, or the one that failed last, of each tunnel that has one. The target
// of a failed move is the operation's result reference. A failure counts until the tunnel's next patch operation: any
// later change to the tunnel (or a new address change) replaces it.
//
// NavigationGated is the public tunnels with an HTTP route whose browser page loads must sign in on the Free plan
// (paperboat.workspace_navigation_gated, the same test the edge snapshot uses).
//
// AttachedTeams is the teams the owner attached each tunnel to. Targets is each tunnel's first route's origin, with
// what all its routes are.
// AllowedViewers is how many people the list of each tunnel that has one lets in. AccessRules is the private tunnels that
// have none and whose team's access rules let teammates in: a web route's, since a private TCP one only its owner's machines reach.
//
// EntryRegions is the region of each tunnel with public TCP or UDP ports.
//
// Leases is the lease of each temporary tunnel.
func (r *SQLRepository) ViewFacts(ctx context.Context, accountIDs, tunnelIDs []string) (ViewFacts, error) {
	facts := ViewFacts{AddressChanges: map[string]tunnelshared.AddressChange{}, NavigationGated: map[string]bool{}, AttachedTeams: map[string][]string{}, Targets: map[string]RouteTarget{}, AllowedViewers: map[string]int{}, AccessRules: map[string]bool{}, EntryRegions: map[string]EntryRegion{}, Leases: map[string]leaseFacts{}}
	if len(tunnelIDs) == 0 {
		return facts, nil
	}
	rows, err := r.db.Pool().Query(ctx, `SELECT h.tunnel_id,'moving',h.hostname,'',h.created_at,0
FROM paperboat.tunnel_address_holds h JOIN paperboat.tunnels t ON t.id=h.tunnel_id
WHERE t.account_id=ANY($1::text[]) AND h.tunnel_id=ANY($2::text[]) AND h.kind='incoming'
UNION ALL
SELECT o.resource_id,'failed',coalesce(o.result_reference,''),o.error_code,o.completed_at,0
FROM (SELECT DISTINCT ON (resource_id) resource_id,state,error_code,result_reference,completed_at FROM paperboat.operations
 WHERE account_id=ANY($1::text[]) AND resource_kind='tunnel' AND resource_id=ANY($2::text[]) AND operation_type='tunnel.patch'
 ORDER BY resource_id,created_at DESC,id DESC) o
WHERE o.state='failed' AND o.error_code IN ('tunnel_address_not_ready','subdomain_taken','address_blocked','tunnel_paused','tunnel_deleted')
UNION ALL
SELECT t.id,'gated','','',NULL::timestamptz,0 FROM paperboat.tunnels t
WHERE t.account_id=ANY($1::text[]) AND t.id=ANY($2::text[]) AND t.access_mode='public'
 AND EXISTS(SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol='http')
 AND paperboat.workspace_navigation_gated('tunnel',t.id,t.account_id,t.owner_team_id)
UNION ALL
SELECT b.resource_id,'attached',b.team_id,'',NULL::timestamptz,0 FROM paperboat.team_resource_bindings b
JOIN paperboat.teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
WHERE b.resource_kind='tunnel' AND b.resource_id=ANY($2::text[]) AND b.owner_account=ANY($1::text[]) AND b.active
UNION ALL
SELECT t.id,'region',e.host,to_jsonb(e)::text,NULL::timestamptz,0 FROM paperboat.tunnels t CROSS JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e
WHERE t.account_id=ANY($1::text[]) AND t.id=ANY($2::text[])
UNION ALL
SELECT * FROM (SELECT DISTINCT ON (r.tunnel_id) r.tunnel_id,'target',CASE WHEN r.service_id IS NULL THEN r.origin_address
   ELSE coalesce((SELECT n.name FROM paperboat.machine_port_names n WHERE n.id=r.service_id),'`+removedService+`')||substring(r.origin_address FROM ':[0-9]+$') END,r.origin_scheme,NULL::timestamptz,
  (count(*) OVER (PARTITION BY r.tunnel_id))::int
 FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
 WHERE t.account_id=ANY($1::text[]) AND r.tunnel_id=ANY($2::text[]) AND (r.deleted_at IS NULL OR t.desired_state='deleted')
 ORDER BY r.tunnel_id,r.created_at,r.id) routes
UNION ALL
SELECT DISTINCT r.tunnel_id,'protocol',CASE r.protocol WHEN 'private_tcp' THEN 'tcp' ELSE r.protocol END,'',NULL::timestamptz,0
FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
WHERE t.account_id=ANY($1::text[]) AND r.tunnel_id=ANY($2::text[]) AND r.desired_state='active' AND r.deleted_at IS NULL
UNION ALL
SELECT p.resource_id,'viewers','','',NULL::timestamptz,CASE p.audience WHEN 'specific_emails' THEN cardinality(p.allowed_emails) WHEN 'team' THEN (t.access_mode='public')::int WHEN 'email_domain' THEN 1 ELSE 0 END
FROM paperboat.browser_viewer_policies p JOIN paperboat.tunnels t ON t.id=p.resource_id AND t.account_id=p.owner_account_id AND t.account_id=ANY($1::text[])
WHERE p.resource_kind='tunnel' AND p.resource_id=ANY($2::text[]) AND (t.access_mode='private' OR t.access_mode='public' AND p.audience<>'public')
UNION ALL
-- Who opens these browseraccess decides: applyPrincipal, with the team of the tunnel or of its machine.
SELECT t.id,'rules','','',NULL::timestamptz,0 FROM paperboat.tunnels t
WHERE t.account_id=ANY($1::text[]) AND t.id=ANY($2::text[]) AND t.access_mode='private'
 AND (t.owner_team_id IS NOT NULL OR EXISTS(SELECT 1 FROM paperboat.user_machines m WHERE m.id=t.created_by_host_id AND m.user_id=t.account_id AND m.owner_team_id IS NOT NULL
  AND m.revoked_at IS NULL AND m.deleted_at IS NULL))
 AND EXISTS(SELECT 1 FROM paperboat.tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol='http' AND r.desired_state='active' AND r.deleted_at IS NULL)
 AND NOT EXISTS(SELECT 1 FROM paperboat.browser_viewer_policies p WHERE p.resource_kind='tunnel' AND p.resource_id=t.id AND p.owner_account_id=t.account_id)
UNION ALL
SELECT l.tunnel_id,'lease','',jsonb_build_object('owner_session_id',l.owner_session_id,'owner_session_kind',l.owner_session_kind,'deadline',l.lease_deadline,
  'last_renewed_at',l.last_renewed_at,'end_reason',l.end_reason,'host_header',r.host_override,
  'domains',EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE d.tunnel_id=t.id),
  -- A managed name resolves to every live managed edge and edges do not forward, so each must serve the route first. A
  -- customer's own edges are reached by their own domain.
  'served',paperboat.workspace_edge_mode(t.account_id,t.owner_team_id)<>'managed-only' OR paperboat.endpoint_route_ready(r.id,now(),true))::text,NULL::timestamptz,0
FROM paperboat.tunnel_leases l JOIN paperboat.tunnels t ON t.id=l.tunnel_id JOIN paperboat.tunnel_routes r ON r.id='rte_'||t.id||'_default'
WHERE t.account_id=ANY($1::text[]) AND t.id=ANY($2::text[])`, accountIDs, tunnelIDs)
	if err != nil {
		return ViewFacts{}, translate(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var change tunnelshared.AddressChange
		var at *time.Time
		var routes int
		if err := rows.Scan(&id, &change.State, &change.Hostname, &change.ReasonCode, &at, &routes); err != nil {
			return ViewFacts{}, translate(err)
		}
		if change.State == "target" {
			target := facts.Targets[id]
			target.Target, target.Routes = tunnelshared.Target{Scheme: change.ReasonCode, Address: change.Hostname}, routes
			facts.Targets[id] = target
			continue
		}
		if change.State == "protocol" {
			target := facts.Targets[id]
			target.Protocols = append(target.Protocols, change.Hostname)
			slices.Sort(target.Protocols)
			facts.Targets[id] = target
			continue
		}
		if change.State == "viewers" {
			facts.AllowedViewers[id] = routes
			continue
		}
		if change.State == "rules" {
			facts.AccessRules[id] = true
			continue
		}
		if change.State == "gated" {
			facts.NavigationGated[id] = true
			continue
		}
		if change.State == "region" {
			region := EntryRegion{host: change.Hostname}
			if err := json.Unmarshal([]byte(change.ReasonCode), &region.Region); err != nil {
				return ViewFacts{}, err
			}
			facts.EntryRegions[id] = region
			continue
		}
		if change.State == "lease" {
			var lease leaseFacts
			if err := json.Unmarshal([]byte(change.ReasonCode), &lease); err != nil {
				return ViewFacts{}, err
			}
			facts.Leases[id] = lease
			continue
		}
		if change.State == "attached" {
			facts.AttachedTeams[id] = append(facts.AttachedTeams[id], change.Hostname)
			continue
		}
		if at != nil {
			change.UpdatedAt = at.UTC()
		}
		facts.AddressChanges[id] = change
	}
	if err := rows.Err(); err != nil {
		return facts, translate(err)
	}
	var named []string
	for id, lease := range facts.Leases {
		if lease.Domains {
			named = append(named, id)
		}
	}
	if len(named) == 0 {
		return facts, nil
	}
	facts.LeaseDomains, err = r.leaseDomains(ctx, named)
	return facts, err
}
