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
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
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
			case "tunnels_standing_stable_endpoint", "managed_hostname_reserved":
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
			if pgErr.ConstraintName == "tunnel_region_domain" {
				return ownDomainError{pgErr.Message}
			}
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
	// tunnel IDs and searchable in logs.
	return sharedtunnel.DefaultRouteID(tunnelID)
}

// decoratePublicEndpoints changes only API return values; the managed endpoint stays the internal identity. A tunnel
// with only public TCP or UDP ports is shown as host:port under its entry region's name. A self-hosted URL is shown
// only once its certificate is ready, and a route needs an exact custom domain to have one.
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
	// What waits for a machine that is away says so; a state of its region or domain below goes before it.
	var waiting []string
	for _, t := range tunnels {
		if t.DesiredState == DesiredActive && t.SummaryCode == "pending" {
			waiting = append(waiting, t.ID)
		}
	}
	if len(waiting) > 0 {
		rows, err := r.db.Pool().Query(ctx, `SELECT t.id FROM paperboat.tunnels t JOIN paperboat.user_machines m ON m.id=t.created_by_host_id WHERE t.id=ANY($1::text[]) AND NOT m.online`, waiting)
		if err != nil {
			return err
		}
		away, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range away {
			tunnels[index[id]].SummaryCode = connectorOffline
		}
	}
	details, err := tunnelstore.PublicEndpoints(ctx, r.db.Pool(), ids)
	if err != nil {
		return err
	}
	for id, row := range details {
		i := index[id]
		if row.Port != 0 {
			if (row.RegionID == "" && row.SelfHosted || row.RegionID != "" && !row.RegionOnline) && tunnels[i].DesiredState == DesiredActive {
				tunnels[i].SummaryCode = "region_down"
			}
			if row.RegionHost == "" && row.SelfHosted { // no server, or none with a known address: Paperboat's name would lead to other tunnels
				if tunnels[i].DesiredState == DesiredActive && tunnels[i].SummaryCode != "region_down" {
					tunnels[i].SummaryCode = "address_pending"
				}
				tunnels[i].StableEndpoint = ""
				continue
			}
			portHost := cmp.Or(row.RegionHost, strings.TrimPrefix(tunnels[i].StableEndpoint, "https://"))
			tunnels[i].StableEndpoint = net.JoinHostPort(portHost, strconv.Itoa(row.Port))
			continue
		}
		if row.Taken && !row.SelfHosted {
			tunnels[i].StableEndpoint = ""
			continue
		}
		tunnels[i].StableEndpoint = row.Endpoint
		if row.DomainRequired && tunnels[i].DesiredState == DesiredActive {
			tunnels[i].SummaryCode = "custom_domain_required"
		}
	}
	return nil
}
