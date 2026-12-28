package tunnelv1

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// OriginHealthMaxAge is how long an unreachable report keeps the tunnel's origin down. The host
// repeats an unreachable state every 30 seconds, so a missing refresh ages the state out.
const OriginHealthMaxAge = 60 * time.Second

// OriginRouteReport is one route's origin state as reported by the machine that serves the tunnel.
type OriginRouteReport struct {
	TunnelID string
	RouteID  string
	State    string // "ready" or "unreachable"
	Code     string // refused, timeout, unreachable, tls, redirect_loop, certificate_changed or blocked when unreachable; "" or udp_over_tcp when ready
	// CertificatePin is the certificate an unreachable app showed that nobody vouches for (code tls), or "".
	CertificatePin string
	ObservedAt     time.Time
}

// RecordOriginHealth stores the latest origin state per route reported by the machine and writes a
// tunnel log line when a route changes between reachable and unreachable; the tunnel's health follows at once. Routes
// that are not active or whose tunnel the machine does not serve are ignored:
// the report is a request, not authority.
func (r *SQLRepository) RecordOriginHealth(ctx context.Context, machineID, correlationID string, routes []OriginRouteReport, now time.Time) error {
	if machineID == "" || len(routes) == 0 {
		return ErrInvalidInput
	}
	var changed map[string][]string // the tunnels whose origin went down or came back, by account
	err := r.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		changed = map[string][]string{}
		for _, route := range routes {
			var accountID string
			err := tx.QueryRow(ctx, `SELECT t.account_id FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id
JOIN endpoints e ON e.tunnel_id=t.id AND e.agent_machine_id=$1 AND e.desired_state='active'
WHERE r.id=$2 AND r.tunnel_id=$3 AND r.desired_state='active' AND r.deleted_at IS NULL`,
				machineID, route.RouteID, route.TunnelID).Scan(&accountID)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read route for origin health: %w", err)
			}
			var previous sql.NullString
			err = tx.QueryRow(ctx, `SELECT state FROM tunnel_route_origin_health WHERE route_id=$1 AND machine_id=$2 FOR UPDATE`, route.RouteID, machineID).Scan(&previous)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("read previous origin health: %w", err)
			}
			code := sql.NullString{String: route.Code, Valid: route.Code != ""}
			if _, err := tx.Exec(ctx, `INSERT INTO tunnel_route_origin_health(route_id,machine_id,tunnel_id,state,code,observed_at,reported_at,certificate_pin) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (route_id,machine_id) DO UPDATE SET state=EXCLUDED.state,code=EXCLUDED.code,observed_at=EXCLUDED.observed_at,reported_at=EXCLUDED.reported_at,certificate_pin=EXCLUDED.certificate_pin
WHERE tunnel_route_origin_health.observed_at<=EXCLUDED.observed_at`, route.RouteID, machineID, route.TunnelID, route.State, code, route.ObservedAt.UTC(), now.UTC(), nullableString(route.CertificatePin)); err != nil {
				return fmt.Errorf("store origin health: %w", err)
			}
			wasUnreachable := previous.Valid && previous.String == "unreachable"
			isUnreachable := route.State == "unreachable"
			if wasUnreachable == isUnreachable || !previous.Valid && !isUnreachable {
				continue
			}
			level, logCode, message := "warn", "tunnel_origin_unreachable", "The local app for this route is not reachable ("+route.Code+")."
			switch route.Code {
			case "redirect_loop":
				message = "The app behind this route redirects visitors to HTTPS on the address they already use, so browsers loop."
			case "certificate_changed":
				message = "The app behind this route presents a different certificate from the pinned one; Paperboat refuses it until the route is re-pinned."
			case wire.OriginBlocked:
				message = "This route points at an address its tunnel does not open."
			}
			if !isUnreachable {
				level, logCode, message = "info", "tunnel_origin_recovered", "The local app for this route is reachable again."
			}
			digest := sha256.Sum256([]byte(route.RouteID + "\x00" + machineID + "\x00" + route.State + "\x00" + route.ObservedAt.UTC().Format(time.RFC3339Nano)))
			id := "log_origin_" + hex.EncodeToString(digest[:12])
			if _, err := tx.Queries().CreateTunnelLogEntryV1(ctx, dbsqlc.CreateTunnelLogEntryV1Params{
				ID: id, AccountID: accountID, TunnelID: nullableString(route.TunnelID), RouteID: nullableString(route.RouteID),
				Level: level, Component: "agent", Code: logCode, Message: message, Metadata: []byte(`{}`), CorrelationID: correlationID, OccurredAt: route.ObservedAt.UTC(),
			}); err != nil {
				return translate(err)
			}
			changed[accountID] = append(changed[accountID], route.TunnelID)
		}
		return nil
	})
	for account, tunnels := range changed {
		if err != nil {
			break
		}
		err = r.RefreshHealth(ctx, account, tunnels)
	}
	return err
}
