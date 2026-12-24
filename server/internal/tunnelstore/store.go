package tunnelstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	ErrHostnameModeConflict    = errors.New("hostname already uses TLS pass-through on port 443")
	ErrConflict                = errors.New("tunnel persistence conflict")
	ErrConstraint              = errors.New("tunnel persistence constraint violation")
	ErrGenerationConflict      = errors.New("tunnel generation conflict")
	ErrIdempotencyConflict     = errors.New("idempotency key reused with different input")
	ErrInvalidInput            = errors.New("invalid tunnel input")
	ErrNotFound                = errors.New("tunnel not found")
	ErrOperationNotCancellable = errors.New("tunnel operation cannot be cancelled safely")
)

type Store struct {
	db            *db.DB
	now           func() time.Time
	leaseDomains  LeaseDomains
	refreshHealth func(ctx context.Context, accountID, tunnelID string) error
}

// LeaseDomains writes the custom hostnames a temporary tunnel is created with (tunnelv1.SQLRepository).
type LeaseDomains interface {
	CreateLeaseDomainsTx(context.Context, *db.Tx, LeaseDomainsInput) error
}

type LeaseDomainsInput struct {
	AccountID      string
	OwnerTeamID    sql.NullString
	TunnelID       string
	RouteID        string
	StableEndpoint string
	Hostnames      []string
	Now            time.Time
}

func (s *Store) ConfigureLeaseDomains(domains LeaseDomains) { s.leaseDomains = domains }

// ConfigureTunnelHealth sets what projects a tunnel's health and settles its operations (tunnelv1.RefreshHealth).
func (s *Store) ConfigureTunnelHealth(refresh func(ctx context.Context, accountID, tunnelID string) error) {
	s.refreshHealth = refresh
}

func (s *Store) GetOperation(ctx context.Context, accountID, operationID string) (dbsqlc.Operation, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(operationID) == "" {
		return dbsqlc.Operation{}, ErrInvalidInput
	}
	var owner string
	if err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		owner, err = resolveWorkspaceOperationAccount(ctx, tx, accountID, operationID)
		return err
	}); err != nil {
		return dbsqlc.Operation{}, err
	}
	accountID = owner
	operation, err := s.db.Queries().GetTunnelOperation(ctx, dbsqlc.GetTunnelOperationParams{
		ID: operationID, AccountID: accountID,
	})
	if err == nil && s.refreshHealth != nil && (operation.State == "pending" || operation.State == "running") && (operation.ResourceKind == "tunnel" || operation.OperationType == "route.delete") {
		// An edge that never connects stops counting after a while (endpoint_route_ready), and nothing reports that:
		// whoever waits for the operation projects its tunnel's health.
		tunnelID := operation.ResourceID.String
		if operation.ResourceKind == "route" {
			if err := s.db.Pool().QueryRow(ctx, `SELECT coalesce((SELECT tunnel_id FROM tunnel_routes WHERE id=$1),'')`, tunnelID).Scan(&tunnelID); err != nil {
				return dbsqlc.Operation{}, translate(err)
			}
		}
		if tunnelID != "" {
			if err := s.refreshHealth(ctx, accountID, tunnelID); err != nil {
				return dbsqlc.Operation{}, translate(err)
			}
			operation, err = s.db.Queries().GetTunnelOperation(ctx, dbsqlc.GetTunnelOperationParams{ID: operationID, AccountID: accountID})
		}
	}
	if err == nil && (operation.OperationType == "route.delete" || operation.OperationType == "route.create" || operation.OperationType == "route.patch") && (operation.State == "pending" || operation.State == "running") {
		// Deletion completes only after the committed serving config excludes the
		// route and every old assignment has acknowledged withdrawal. Polling also
		// owns this projection when deleting the final route yields no ready event.
		result, refreshErr := s.db.Pool().Exec(ctx, `UPDATE operations o
 SET state=CASE WHEN o.operation_type='route.delete' THEN 'succeeded' ELSE 'failed' END,
 phase=CASE WHEN o.operation_type='route.delete' THEN 'ready' ELSE 'failed' END,progress=100,retrying=false,next_retry_at=NULL,
 error_code=CASE WHEN o.operation_type='route.delete' THEN NULL ELSE 'route_deleted' END,completed_at=$3,updated_at=$3
 FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
 WHERE o.id=$2 AND o.account_id=$1 AND o.resource_kind='route' AND o.resource_id=r.id
 AND o.operation_type IN ('route.delete','route.create','route.patch') AND o.state IN ('pending','running') AND t.account_id=$1
 AND r.deleted_at IS NOT NULL
 AND (o.operation_type<>'route.delete' OR (
 NOT EXISTS (SELECT 1 FROM endpoint_routes er JOIN endpoint_edge_assignments x ON x.route_id=er.id WHERE er.tunnel_route_id=r.id AND x.desired='active')
 AND (t.desired_state='deleted' OR (
 (t.summary_code IN ('ready','origin_unreachable') OR NOT EXISTS (SELECT 1 FROM tunnel_routes remaining WHERE remaining.tunnel_id=t.id AND remaining.desired_state='active' AND remaining.deleted_at IS NULL))
 AND EXISTS (
 SELECT 1 FROM tunnel_config_generations g WHERE g.tunnel_id=t.id AND g.activation_state='active'
 AND g.created_at>=r.deleted_at AND NOT EXISTS (
 SELECT 1 FROM jsonb_array_elements(convert_from(g.snapshot,'UTF8')::jsonb->'routes') configured WHERE configured->>'id'=r.id)
 )))))`, accountID, operationID, s.now())
		if refreshErr != nil {
			return dbsqlc.Operation{}, translate(refreshErr)
		}
		if result.RowsAffected() == 1 {
			operation, err = s.db.Queries().GetTunnelOperation(ctx, dbsqlc.GetTunnelOperationParams{ID: operationID, AccountID: accountID})
		}
	}
	if err == nil && (operation.OperationType == "route.create" || operation.OperationType == "route.patch") && (operation.State == "pending" || operation.State == "running") {
		// Adding or changing a route is done when the edge serves its current generation, which is
		// also what the tunnel status reports as ready. Nothing else marks these operations
		// succeeded, so a --wait on `route add` never ended.
		result, refreshErr := s.db.Pool().Exec(ctx, `UPDATE operations o
 SET state='succeeded',phase='ready',progress=100,outcome='changed',retrying=false,next_retry_at=NULL,error_code=NULL,completed_at=$3,updated_at=$3
 FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
 WHERE o.id=$2 AND o.account_id=$1 AND o.resource_kind='route' AND o.resource_id=r.id
 AND o.operation_type IN ('route.create','route.patch') AND o.state IN ('pending','running') AND t.account_id=$1
 AND r.deleted_at IS NULL AND r.desired_state='active'
 -- Every live holder edge serves the current generation, so the first request on either edge of the pair works. A route
 -- at a name its tunnel does not hold yet (its domain is bound to it next) is not served: there is nothing to wait for.
 AND (NOT EXISTS (SELECT 1 FROM paperboat.tunnel_has_name(t.id, COALESCE(r.match_hostname, '*.' || r.wildcard_suffix, substring(t.stable_endpoint from 9)))) OR coalesce((SELECT bool_and(er.revision=r.generation AND paperboat.endpoint_route_ready(er.id,$3,true))
   FROM endpoint_routes er WHERE er.tunnel_route_id=r.id),false))`, accountID, operationID, s.now())
		if refreshErr != nil {
			return dbsqlc.Operation{}, translate(refreshErr)
		}
		if result.RowsAffected() == 1 {
			operation, err = s.db.Queries().GetTunnelOperation(ctx, dbsqlc.GetTunnelOperationParams{ID: operationID, AccountID: accountID})
		}
	}
	return operation, translate(err)
}

type CancelOperationInput struct {
	OperationID     string
	AccountID       string
	AuditEventID    string
	ActorID         string
	ActorType       string
	RequestID       string
	CorrelationID   string
	SourceMachineID string
}

type CancelOperationResult struct {
	Operation dbsqlc.Operation
	Replayed  bool
}

func (s *Store) CancelOperation(ctx context.Context, input CancelOperationInput) (CancelOperationResult, error) {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "account_id": input.AccountID,
		"audit_event_id": input.AuditEventID, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return CancelOperationResult{}, fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if !validActorType(input.ActorType) {
		return CancelOperationResult{}, fmt.Errorf("%w: unsupported actor type", ErrInvalidInput)
	}
	var result CancelOperationResult
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		input := input // the transaction may run again, and then asks for the caller again
		if ws, selected := workspace.FromContext(ctx); selected {
			if err := teams.LockFor(ctx, tx, ws.TeamID); err != nil {
				return err
			}
		}
		owner, err := resolveWorkspaceOperationAccount(ctx, tx, input.AccountID, input.OperationID)
		if err != nil {
			return err
		}
		input.AccountID = owner
		queries := tx.Queries()
		operation, err := queries.GetTunnelOperation(ctx, dbsqlc.GetTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID,
		})
		if err != nil {
			return translate(err)
		}
		switch operation.State {
		case "cancelled":
			result = CancelOperationResult{Operation: operation, Replayed: true}
			return nil
		case "succeeded", "failed":
			result = CancelOperationResult{Operation: operation, Replayed: true}
			return nil
		case "running", "uncertain":
			return ErrOperationNotCancellable
		case "pending":
		default:
			return ErrOperationNotCancellable
		}
		now := s.now()
		operation, err = queries.CancelPendingTunnelOperation(ctx, dbsqlc.CancelPendingTunnelOperationParams{
			Now: now, ID: input.OperationID, AccountID: input.AccountID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOperationNotCancellable
		}
		if err != nil {
			return translate(err)
		}
		metadata, err := canonicalSafeJSON([]byte(fmt.Sprintf(`{"operation_type":%q,"previous_state":"pending"}`, operation.OperationType)))
		if err != nil {
			return err
		}
		err = audit.WriteTunnelTx(ctx, queries, dbsqlc.InsertTunnelAuditEventParams{
			ID: input.AuditEventID, AccountID: nullString(input.AccountID), ActorID: nullString(input.ActorID),
			ActorUserID: actorUserID(input.ActorType, input.ActorID), ActorType: input.ActorType, EventType: "tunnel.operation_cancelled",
			ChangeType: "cancel", Outcome: operation.Outcome, ResourceType: "operation", ResourceID: operation.ID,
			IdempotencyKey: nullString("operation.cancel:" + operation.ID), RequestID: nullString(input.RequestID),
			CorrelationID: nullString(input.CorrelationID), SourceMachineID: nullString(input.SourceMachineID),
			Metadata: metadata, CreatedAt: now,
		})
		if err != nil {
			return translate(err)
		}
		result.Operation = operation
		return nil
	})
	return result, err
}

type ListEventsInput struct {
	AccountID, ResourceType, ResourceID string
	AfterSequence                       int64
	Limit                               int32
}

func (s *Store) ListEvents(ctx context.Context, input ListEventsInput) (events []audit.Row, err error) {
	if input.AccountID == "" || input.ResourceType == "" || input.ResourceID == "" || input.AfterSequence < 0 || input.Limit < 1 || input.Limit > 201 {
		return nil, ErrInvalidInput
	}
	owner, scopeErr := s.ResolveWorkspaceResourceAccount(ctx, input.AccountID, input.ResourceType, input.ResourceID)
	if scopeErr != nil {
		return nil, scopeErr
	}
	read := audit.Read{Above: input.AfterSequence, OldestFirst: true}
	read.Filter(`account_id=?`, owner, func(e *audit.Head) bool { return e.AccountID == owner })
	read.Filter(`resource_type=?`, input.ResourceType, func(e *audit.Head) bool { return e.ResourceType == input.ResourceType })
	read.Filter(`resource_id=?`, input.ResourceID, func(e *audit.Head) bool { return e.ResourceID == input.ResourceID }, audit.Term(audit.TermResource, input.ResourceID))
	err = s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		if input.ResourceType == "tunnel" {
			if err := teams.SSOCheckTunnelTx(ctx, tx, input.ResourceID, input.AccountID); err != nil {
				return err
			}
		}
		events, err = read.PageTx(ctx, tx, int(input.Limit))
		return err
	})
	return events, translate(err)
}

func New(database *db.DB) (*Store, error) {
	if database == nil {
		return nil, fmt.Errorf("%w: database is required", ErrInvalidInput)
	}
	return &Store{db: database, now: func() time.Time { return time.Now().UTC() }}, nil
}

func canonicalSafeJSON(raw []byte) ([]byte, error) {
	if err := canonicaljson.RejectDuplicateFields(raw); err != nil {
		return nil, fmt.Errorf("%w: invalid or duplicate-field JSON", ErrInvalidInput)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("%w: invalid JSON", ErrInvalidInput)
	}
	if forbiddenJSONKey(value) {
		return nil, fmt.Errorf("%w: reusable credential or payload field is forbidden", ErrInvalidInput)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: canonicalize JSON", ErrInvalidInput)
	}
	return canonical, nil
}

func forbiddenJSONKey(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(key))
			switch normalized {
			case "accesstoken", "apikey", "authorization", "clientsecret", "cookie", "headers", "password", "privatekey", "refreshtoken", "requestbody", "requestheaders", "responsebody", "responseheaders", "secret", "sessiontoken", "setcookie", "token":
				return true
			}
			if forbiddenJSONKey(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if forbiddenJSONKey(child) {
				return true
			}
		}
	case string:
		upper := strings.ToUpper(strings.TrimSpace(typed))
		if strings.HasPrefix(upper, "BEARER ") || strings.Contains(upper, "BEGIN PRIVATE KEY") {
			return true
		}
		if parsed, err := url.Parse(typed); err == nil && parsed.IsAbs() {
			if parsed.User != nil {
				return true
			}
			for key := range parsed.Query() {
				normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(key))
				switch normalized {
				case "accesstoken", "apikey", "authorization", "clientsecret", "password", "refreshtoken", "secret", "sessiontoken", "token":
					return true
				}
			}
		}
	}
	return false
}

func nullString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: strings.TrimSpace(value) != ""}
}

func actorUserID(actorType, actorID string) sql.NullString {
	if actorType == "user" {
		return nullString(actorID)
	}
	return sql.NullString{}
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
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			if pgErr.ConstraintName == "shared_443_hostname_mode_conflict" {
				return ErrHostnameModeConflict
			}
			return fmt.Errorf("%w: %s", ErrConflict, pgErr.ConstraintName)
		case "23503", "23514", "23502":
			return fmt.Errorf("%w: %s", ErrConstraint, pgErr.ConstraintName)
		}
	}
	return err
}
