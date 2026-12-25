package nativeprivateaccess

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

type SQLResolver struct {
	AdmissionLifetime time.Duration
	store             *db.DB
	database          *sql.DB
	now               func() time.Time
	sessions          sessionGate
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
	if in.ResourceKind != "machine_service" {
		return r.resolveNetwork(ctx, in)
	}
	return r.resolveMachineService(ctx, in)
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
