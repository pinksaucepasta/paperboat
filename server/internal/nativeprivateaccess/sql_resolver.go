package nativeprivateaccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

type SQLResolver struct {
	AdmissionLifetime time.Duration
	// Flows writes refusals into the network log (nil: not recorded).
	Flows    *flowlog.Service
	store    *db.DB
	database *sql.DB
	now      func() time.Time
	sessions sessionGate
}

func NewSQLResolver(database *db.DB) (*SQLResolver, error) {
	if database == nil || database.SQL() == nil {
		return nil, ErrInvalid
	}
	return &SQLResolver{store: database, database: database.SQL(), now: func() time.Time { return time.Now().UTC() }}, nil
}

// ResolveNativePrivate authorizes an explicit machine service, published LAN service or exit target independently
// of terminal sessions, using current owner/team policy and runtime state.
func (r *SQLResolver) ResolveNativePrivate(ctx context.Context, in Request) (Target, error) {
	if r == nil || r.database == nil || ctx == nil || in.AccountID == "" || in.UserID != in.AccountID || in.CLIClientSessionID == "" || !validRequest(in) || !routeOf(in.RouteID, in.Protocol) {
		return Target{}, ErrInvalid
	}
	if token, ok := auth.SDKSessionFromContext(ctx); ok {
		if err := planlimits.AllowSDKRequest(in.UserID, token, "descriptors"); err != nil {
			return Target{}, err
		}
	}
	var refused string
	resolve := r.resolveMachineService
	if in.ResourceKind != "machine_service" {
		resolve = r.resolveNetwork
	}
	target, err := resolve(ctx, in, &refused)
	if err != nil && refused != "" {
		r.recordRefusal(ctx, in, refused)
	}
	return target, err
}

// refusalReason is the flow log's reason for a refusal of access; "" for any other failure.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, ErrPortNotAllowed):
		return "port_not_allowed"
	case errors.Is(err, machineservices.ErrTeamPrivateAccessOff):
		return "private_access_off"
	case errors.Is(err, teams.ErrSSORequired):
		return "team_sso_required"
	case errors.Is(err, auth.ErrOutsideTokenScope):
		return "outside_token_scope"
	case errors.Is(err, auth.ErrOutsideReach):
		return "outside_recipe_reach"
	case errors.Is(err, ErrDeniedByRule), errors.Is(err, ErrDenied):
		return "policy"
	}
	return ""
}

// recordRefusal writes the refusal into the network log, after its transaction ended. A failed write is reported,
// never returned in place of the refusal.
func (r *SQLResolver) recordRefusal(ctx context.Context, in Request, reason string) {
	if r.Flows == nil {
		return
	}
	refusal := flowlog.Refusal{Machine: in.ResourceID, Actor: in.UserID, Consumer: "private_" + in.Protocol, Reason: reason, CLISession: in.CLIClientSessionID}
	if scope, ok := workspace.FromContext(ctx); ok && scope.TeamID != "" {
		refusal.Workspace = "team:" + scope.TeamID
	}
	switch _, port, _ := strings.Cut(in.RouteID, ":"); in.ResourceKind {
	case "machine_exit":
		refusal.Consumer = nativeflow.ExitNode // never its destination
	case "machine_lan_service":
		refusal.Service, refusal.Target = in.ServiceID, in.TargetAddress
	default:
		refusal.Target = port
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.Flows.RecordDenied(write, refusal); err != nil {
		supportreport.CaptureFromContext(ctx, "paperboat-server", "http_machines", "service_error", "machine_access_denied_audit_failed", err)
	}
}

func mapResolveError(err error) error {
	if err == nil {
		return nil
	}
	if pureNativeRejection(err, sql.ErrNoRows) {
		return ErrDenied
	}
	return fmt.Errorf("resolve native private target: %w", err)
}
