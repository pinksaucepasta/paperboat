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
	var refused refusal
	resolve := r.resolveMachineService
	if in.ResourceKind != "machine_service" {
		resolve = r.resolveNetwork
	}
	target, err := resolve(ctx, in, &refused)
	if err != nil && refused.reason != "" {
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
	case errors.Is(err, ErrDeniedByRule), errors.Is(err, ErrDenied), portBlocked(err):
		return "policy"
	}
	return ""
}

// refusal is why access was refused, and the workspace that did where the resolver knows it ("team:<id>").
type refusal struct{ reason, workspace string }

// recordRefusal writes the refusal into the network log, after its transaction ended and beside the answer.
func (r *SQLResolver) recordRefusal(ctx context.Context, in Request, refused refusal) {
	if r.Flows == nil {
		return
	}
	entry := flowlog.Refusal{Machine: in.ResourceID, Actor: in.UserID, Consumer: "private_" + in.Protocol, Reason: refused.reason, Workspace: refused.workspace, CLISession: in.CLIClientSessionID}
	// The token's or recipe's limit is the selected workspace's own. Anything else may be another team's of the machine.
	if scope, ok := workspace.FromContext(ctx); ok && scope.TeamID != "" && (refused.reason == "outside_token_scope" || refused.reason == "outside_recipe_reach") {
		entry.Workspace = "team:" + scope.TeamID
	}
	switch _, port, _ := strings.Cut(in.RouteID, ":"); in.ResourceKind {
	case "machine_exit":
		entry.Consumer = nativeflow.ExitNode // never its destination
	case "machine_lan_service":
		entry.Service, entry.Target = in.ServiceID, in.TargetAddress
	default:
		entry.Target = port
	}
	r.Flows.Later(ctx, "http_network", func(ctx context.Context) error { return r.Flows.RecordDenied(ctx, entry) })
}

// announcementError is why a machine's current announcement could not be read for a caller whose access is allowed:
// ErrMachineOffline while the machine is only not connected, ErrDenied when it or the caller's sign-in is gone.
func announcementError(ctx context.Context, tx *sql.Tx, in Request, now time.Time, err error) error {
	if !pureNativeRejection(err, sql.ErrNoRows) {
		return mapResolveError(err)
	}
	var offline bool
	if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c WHERE c.id=$1 AND c.user_id=$2 AND c.state='active' AND c.revoked_at IS NULL)
	 AND EXISTS(SELECT 1 FROM paperboat.user_machines m JOIN paperboat.control_environments env ON env.id=m.environment_id AND env.owner_user_id=m.user_id AND env.desired_state='active' AND env.revoked_at IS NULL
	  WHERE m.id=$3 AND m.state IN ('online','offline','disconnected') AND NOT (m.online AND m.state='online' AND EXISTS(SELECT 1 FROM paperboat.machine_service_snapshots s WHERE s.machine_id=m.id AND s.installation_generation=m.installation_generation AND s.expires_at>$4)))`,
		in.CLIClientSessionID, in.UserID, in.ResourceID, now).Scan(&offline); e != nil {
		return mapResolveError(e)
	}
	if offline {
		return ErrMachineOffline
	}
	return ErrDenied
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
