package tunnelv1

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	sharedtunnel "github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// takeExpiredNameTx frees name for another tunnel of the account or team when an expired one holds it. That one can still
// be extended, so it is kept and goes by its ID.
func takeExpiredNameTx(ctx context.Context, tx *db.Tx, account string, team sql.NullString, name string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE tunnels SET name=id,updated_at=$4 WHERE name=$1 AND deleted_at IS NULL AND expires_at<=$4
 AND CASE WHEN $3::text IS NULL THEN account_id=$2 AND owner_team_id IS NULL ELSE owner_team_id=$3 END`, name, account, team, now)
	return translate(err)
}

func updateTunnelFields(ctx context.Context, tx *db.Tx, input PatchRecord, now time.Time) (dbsqlc.Tunnel, error) {
	var name sql.NullString
	if input.Name != nil {
		name = nullableString(*input.Name)
	}
	var accessMode sql.NullString
	if input.AccessMode != nil {
		accessMode = nullableString(*input.AccessMode)
	}
	var expiresAt sql.NullTime
	if input.ExpiresAt != nil {
		expiresAt = sql.NullTime{Time: input.ExpiresAt.UTC(), Valid: true}
	}
	tunnel, err := tx.Queries().UpdateTunnelFieldsV1(ctx, dbsqlc.UpdateTunnelFieldsV1Params{
		NameSet: input.Name != nil, Name: name, AccessModeSet: input.AccessMode != nil, AccessMode: accessMode,
		ExpiresAtSet: input.ExpirySet, ExpiresAt: expiresAt, Now: now, ID: input.TunnelID,
		AccountID: input.AccountID, ExpectedGeneration: input.ExpectedGeneration,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbsqlc.Tunnel{}, ErrGenerationConflict
	}
	return tunnel, translate(err)
}

// viewerListEndsTx reports whether choosing this access mode, even the one it has, ends a saved list of people: the mode
// alone then says who can open it. The caller holds the tunnel's lock.
func viewerListEndsTx(ctx context.Context, tx *db.Tx, tunnelID, mode string) (ends bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM browser_viewer_policies WHERE resource_kind='tunnel' AND resource_id=$1 AND audience<>$2)`,
		tunnelID, endedAudience(mode)).Scan(&ends)
	return ends, translate(err)
}

// endedAudience is what the row of an ended list says. A team's tunnel reads no row, so there it waits for the owner only.
func endedAudience(mode string) string {
	if mode == AccessPublic {
		return "public"
	}
	return "owner"
}

// endViewerListTx ends it. The row stays, at its next generation, so a list read before cannot be saved over the choice.
func endViewerListTx(ctx context.Context, tx *db.Tx, tunnelID, mode, actor string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE browser_viewer_policies SET audience=$2,team_id=NULL,allowed_emails='{}',email_domain=NULL,
 generation=generation+1,updated_by_account=$3,updated_at=$4 WHERE resource_kind='tunnel' AND resource_id=$1`, tunnelID, endedAudience(mode), actor, now)
	return translate(err)
}

func patchChanges(current dbsqlc.Tunnel, input PatchRecord) bool {
	if input.Name != nil && current.Name != *input.Name {
		return true
	}
	if input.AccessMode != nil && current.AccessMode != *input.AccessMode {
		return true
	}
	if input.ExpirySet {
		if input.ExpiresAt == nil {
			return current.ExpiresAt.Valid
		}
		return !current.ExpiresAt.Valid || !current.ExpiresAt.Time.Equal(input.ExpiresAt.UTC())
	}
	return false
}

func expiryOutcome(previous, updated dbsqlc.Tunnel) string {
	if previous.SummaryCode == updated.SummaryCode || updated.SummaryCode != "expired" {
		return "unchanged"
	}
	return "changed"
}

func stateOperationName(state string) string {
	switch state {
	case DesiredPaused:
		return "paused"
	case DesiredActive:
		return "resumed"
	case DesiredDeleted:
		return "deleted"
	default:
		return "state_changed"
	}
}

func validateCreateRecord(input CreateRecord) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "tunnel_id": input.TunnelID,
		"stable_endpoint_id": input.StableEndpointID, "stable_endpoint": input.StableEndpoint,
		"account_id": input.AccountID, "name": input.Name, "access_mode": input.AccessMode,
		"idempotency_key": input.IdempotencyKey, "actor_id": input.ActorID,
		"host_id": input.HostID, "actor_type": input.ActorType, "correlation_id": input.CorrelationID,
		"audit_event_id": input.AuditEventID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.RequestHash == ([sha256.Size]byte{}) {
		return fmt.Errorf("%w: request hash is required", ErrInvalidInput)
	}
	if _, err := validateTunnelName(input.Name); err != nil {
		return err
	}
	if err := validateStableEndpointForID(input.StableEndpoint, input.StableEndpointID); err != nil {
		return err
	}
	if !validActorType(input.ActorType) {
		return fmt.Errorf("%w: actor type is invalid", ErrInvalidInput)
	}
	if !validAccessMode(input.AccessMode) {
		return fmt.Errorf("%w: access mode is invalid", ErrInvalidInput)
	}
	// The edge and native private access open TCP for private tunnels only; a team tunnel serves HTTP.
	if input.AccessMode == AccessTeam && input.Origin.Scheme == "tcp" {
		return fmt.Errorf("%w: a team tunnel serves HTTP; create a TCP tunnel as private", ErrInvalidInput)
	}
	if input.AccessMode != AccessPublic && input.Origin.Scheme == "udp" {
		return fmt.Errorf("%w: a UDP tunnel is public; create it with public access", ErrInvalidInput)
	}
	if input.UDPOrigin != nil {
		if input.UDPOrigin.Scheme != "udp" || input.Origin.Scheme != "tcp" || input.AccessMode != AccessPublic {
			return fmt.Errorf("%w: udp_origin adds a UDP service to a public TCP tunnel", ErrInvalidInput)
		}
		if err := validateOrigin(*input.UDPOrigin); err != nil {
			return err
		}
		if err := checkTargetHere("udp", "udp", input.UDPOrigin.Address); err != nil {
			return err
		}
	}
	if err := validateOrigin(input.Origin); err != nil {
		return err
	}
	return checkTargetHere(createProtocol(input.AccessMode, input.Origin.Scheme), input.Origin.Scheme, input.Origin.Address)
}

// origins are the services a new tunnel starts with.
func (input CreateRecord) origins() []OriginRequest {
	if input.UDPOrigin == nil {
		return []OriginRequest{input.Origin}
	}
	return []OriginRequest{input.Origin, *input.UDPOrigin}
}

func validAccessMode(value string) bool {
	return value == AccessPublic || value == AccessPrivate || value == AccessTeam
}

func validatePatchRecord(input PatchRecord) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "audit_event_id": input.AuditEventID,
		"tunnel_id": input.TunnelID, "account_id": input.AccountID,
		"idempotency_key": input.IdempotencyKey, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.ExpectedGeneration < 1 || input.RequestHash == ([sha256.Size]byte{}) {
		return fmt.Errorf("%w: generation and request hash are required", ErrInvalidInput)
	}
	if !validActorType(input.ActorType) {
		return fmt.Errorf("%w: actor type is invalid", ErrInvalidInput)
	}
	if input.Name == nil && input.AccessMode == nil && input.Subdomain == nil && !input.ExpirySet {
		return fmt.Errorf("%w: patch must contain a mutable field", ErrInvalidInput)
	}
	if input.Name != nil && strings.TrimSpace(*input.Name) == "" {
		return fmt.Errorf("%w: name cannot be empty", ErrInvalidInput)
	}
	if input.Name != nil {
		if _, err := validateTunnelName(*input.Name); err != nil {
			return err
		}
	}
	if input.AccessMode != nil && !validAccessMode(*input.AccessMode) {
		return fmt.Errorf("%w: access mode is invalid", ErrInvalidInput)
	}
	if input.ExpiresAt != nil && !input.Now.IsZero() && !input.ExpiresAt.After(input.Now.UTC()) {
		return fmt.Errorf("%w: expiry must be in the future", ErrInvalidInput)
	}
	return nil
}

func validateStateRecord(input StateRecord) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "audit_event_id": input.AuditEventID,
		"tunnel_id": input.TunnelID, "account_id": input.AccountID,
		"idempotency_key": input.IdempotencyKey, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.ExpectedGeneration < 1 || input.RequestHash == ([sha256.Size]byte{}) {
		return fmt.Errorf("%w: generation and request hash are required", ErrInvalidInput)
	}
	if !validActorType(input.ActorType) {
		return fmt.Errorf("%w: actor type is invalid", ErrInvalidInput)
	}
	switch input.DesiredState {
	case DesiredActive, DesiredPaused, DesiredDeleted:
		return nil
	default:
		return fmt.Errorf("%w: unsupported desired state", ErrInvalidInput)
	}
}

func validateOrigin(origin OriginRequest) error {
	return validateOriginRequest(origin)
}

func nullableString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: strings.TrimSpace(value) != ""}
}

func actorUserID(actorType, actorID string) sql.NullString {
	if actorType != "user" {
		return sql.NullString{}
	}
	return nullableString(actorID)
}

// auditActorID permits a host mutation to retain the authenticated user as
// created_by_actor_id while attributing its audit event to the verified host.
// Records constructed by older callers fall back to ActorID.
func auditActorID(actorID, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	return actorID
}

func validActorType(actorType string) bool {
	switch actorType {
	case "user", "host", "system", "edge":
		return true
	default:
		return false
	}
}

func translate(err error) error {
	if err == nil {
		return nil
	}
	pgxNoRows, sole, leaf := solePostgresError(err)
	if !sole {
		return err
	}
	if pgxNoRows {
		return ErrNotFound
	}
	pgErr, ok := leaf.(*pgconn.PgError)
	if ok && pgErr != nil {
		switch pgErr.Code {
		case "23505":
			// Exact names: a substring would misclassify any future constraint that merely contains one of them.
			switch pgErr.ConstraintName {
			case "tunnel_public_ports_owner":
				return regionChoiceError{pgErr.Message} // names the port and the tunnel
			case "custom_hostname_region":
				return regionHostnameError{pgErr.Message}
			case "tunnels_live_stable_endpoint", "managed_hostname_reserved":
				return ErrEndpointConflict
			case "tunnel_address_holds_incoming":
				return ErrAddressChangePending
			case "shared_443_hostname_mode_conflict":
				return fmt.Errorf("%w: %w", ErrRouteConflict, ErrHostnameModeConflict)
			case "tunnels_account_id_name_personal", "tunnels_account_id_name_team":
				return fmt.Errorf("%w: %s", ErrNameConflict, pgErr.ConstraintName)
			case "tunnel_routes_tunnel_id_name_key", "tunnel_routes_id_tunnel_unique":
				return fmt.Errorf("%w: %s", ErrRouteConflict, pgErr.ConstraintName)
			case "tunnel_domains_live_hostname_unique", "domain_bindings_live_hostname_unique":
				return fmt.Errorf("%w: %s", ErrDomainConflict, pgErr.ConstraintName)
			}
			return fmt.Errorf("%w: %s", ErrConflict, pgErr.ConstraintName)
		case "23503", "23514", "23502":
			return fmt.Errorf("%w: %s", ErrInvalidInput, pgErr.ConstraintName)
		}
	}
	return err
}

// solePostgresError follows only bounded linear wrappers and one-child joins.
// Transaction cleanup joins are intentionally left intact so a constraint or
// no-row cause cannot hide an independent rollback failure.
func solePostgresError(err error) (pgxNoRows, ok bool, leaf error) {
	defer func() {
		if recover() != nil {
			pgxNoRows, ok, leaf = false, false, nil
		}
	}()
	pgxNoRows = false
	for depth := 0; err != nil && depth < 32; depth++ {
		if err == pgx.ErrNoRows {
			pgxNoRows = true
		}
		if joined, isJoin := err.(interface{ Unwrap() []error }); isJoin {
			children := joined.Unwrap()
			if len(children) != 1 {
				return false, false, nil
			}
			err = children[0]
			continue
		}
		if wrapped, isWrapped := err.(interface{ Unwrap() error }); isWrapped {
			err = wrapped.Unwrap()
			continue
		}
		return pgxNoRows, true, err
	}
	return false, false, nil
}

func isSolePostgresNoRows(err error) bool {
	noRows, sole, _ := solePostgresError(err)
	return sole && noRows
}

func newRouteID(tunnelID string) string {
	// Route IDs are opaque to callers, but retaining the complete durable tunnel
	// identity makes the deterministic child key collision-free for generated
	// tunnel IDs and searchable in incident logs.
	return sharedtunnel.DefaultRouteID(tunnelID)
}

// decoratePublicEndpoints changes only API return values. The durable managed
// endpoint remains the internal identity used by config generation and switching.
// A tunnel that serves only public TCP or UDP ports is shown at host:port (its first port): no https link opens it. The host is
// its entry region's name or, on own edges, IP address; it is down while no edge of that region serves.
// As for temporary tunnels (decorateLeaseEndpoints), a self-hosted URL is shown only once
// its certificate is ready, and a route needs an exact custom domain to have one.
func (r *SQLRepository) decoratePublicEndpoints(ctx context.Context, tunnels []dbsqlc.Tunnel) error {
	if len(tunnels) == 0 {
		return nil
	}
	ids := make([]string, len(tunnels))
	index := make(map[string]int, len(tunnels))
	for i, t := range tunnels {
		ids[i] = t.ID
		index[t.ID] = i
	}
	rows, err := r.db.Pool().Query(ctx, `SELECT t.id,mode.own,coalesce(port.number,0),coalesce(entry.id,''),coalesce(entry.host,''),coalesce(entry.online,false),coalesce((SELECT 'https://'||d.hostname FROM paperboat.tunnel_domains d JOIN paperboat.tunnel_routes route ON route.id=d.route_id WHERE d.tunnel_id=t.id AND d.account_id=t.account_id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.match_type='exact' AND paperboat.tunnel_domain_certificate_serves(d.certificate_state,d.certificate_reference,d.certificate_expires_at) AND route.protocol='http' AND route.desired_state='active' AND route.deleted_at IS NULL ORDER BY d.hostname LIMIT 1),''),EXISTS(SELECT 1 FROM paperboat.tunnel_routes needed WHERE needed.tunnel_id=t.id AND needed.protocol IN('http','tls') AND needed.desired_state='active' AND needed.deleted_at IS NULL AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE d.route_id=needed.id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.match_type='exact')) FROM paperboat.tunnels t
CROSS JOIN LATERAL (SELECT paperboat.workspace_edge_mode(t.account_id,paperboat.publication_workspace_team('tunnel',t.id))='self-hosted-only' AS own) mode
LEFT JOIN LATERAL (SELECT p.public_tcp_port AS number FROM paperboat.tunnel_routes p WHERE p.tunnel_id=t.id AND p.protocol IN('tcp','udp') AND (p.deleted_at IS NULL OR t.desired_state='deleted')
 AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_routes web WHERE web.tunnel_id=t.id AND web.protocol IN('http','tls') AND (web.deleted_at IS NULL OR t.desired_state='deleted'))
 ORDER BY p.created_at,p.id LIMIT 1) port ON true
LEFT JOIN LATERAL paperboat.tunnel_entry_v1(t.id) entry ON port.number IS NOT NULL
WHERE t.id=ANY($1::text[]) AND (mode.own OR port.number IS NOT NULL)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, endpoint string
		var selfHosted, domainRequired bool
		var port int
		var region EntryRegion
		if err := rows.Scan(&id, &selfHosted, &port, &region.ID, &region.host, &region.Online, &endpoint, &domainRequired); err != nil {
			return err
		}
		i := index[id]
		if port != 0 {
			if (region.ID == "" && selfHosted || region.ID != "" && !region.Online) && tunnels[i].DesiredState == DesiredActive {
				tunnels[i].SummaryCode = "region_down"
			}
			if region.host == "" && selfHosted { // no server, or none with a known address: Paperboat's name would lead to other tunnels
				if tunnels[i].DesiredState == DesiredActive && tunnels[i].SummaryCode != "region_down" {
					tunnels[i].SummaryCode = "address_pending"
				}
				tunnels[i].StableEndpoint = ""
				continue
			}
			portHost := cmp.Or(region.host, strings.TrimPrefix(tunnels[i].StableEndpoint, "https://"))
			tunnels[i].StableEndpoint = net.JoinHostPort(portHost, strconv.Itoa(port))
			continue
		}
		tunnels[i].StableEndpoint = endpoint
		if domainRequired && tunnels[i].DesiredState == DesiredActive {
			tunnels[i].SummaryCode = "custom_domain_required"
		}
	}
	return rows.Err()
}
