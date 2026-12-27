package tunnelv1

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// ServiceTarget asks for a tunnel of a published service: an app, or a port of a device. The server finds its address, and
// the tunnel serves only while the service is there and its owner reaches it (paperboat.tunnel_service_stands).
type ServiceTarget struct {
	ID   string
	Port int
}

// serviceUnavailable is the health code of a tunnel whose service does not stand (refreshHealth).
const serviceUnavailable = "service_unavailable"

// atService puts the service's port in the origins, on this machine until the transaction knows the address (serviceOriginsTx),
// so a tunnel of a service is checked like any other. It starts private: only its owner opens it.
func (input *CreateTunnelRequest) atService() error {
	if input.Service == nil {
		return nil
	}
	if input.Service.ID == "" || len(input.Service.ID) > 128 || input.Service.Port < 1 || input.Service.Port > 65535 {
		return fmt.Errorf("%w: service needs an id and a port", ErrInvalidInput)
	}
	address := "localhost:" + strconv.Itoa(input.Service.Port)
	origins := []*OriginRequest{&input.Origin}
	if input.UDPOrigin != nil {
		udp := *input.UDPOrigin
		input.UDPOrigin = &udp
		origins = append(origins, &udp)
	}
	for _, origin := range origins {
		if origin.Address != "" {
			return fmt.Errorf("%w: a tunnel of a service takes its address from the service", ErrInvalidInput)
		}
		if origin.Scheme == "unix" {
			return fmt.Errorf("%w: a service is reached by http, https, h2c, tcp or udp", ErrInvalidInput)
		}
		origin.Address = address
	}
	if strings.TrimSpace(input.AccessMode) == "" && !strings.EqualFold(strings.TrimSpace(input.Origin.Scheme), "udp") {
		input.AccessMode = AccessPrivate
	}
	return nil
}

// serviceOriginsTx gives the new tunnel's origins the service's present address, when its account may share it from the machine.
func serviceOriginsTx(ctx context.Context, tx *db.Tx, input *CreateRecord) error {
	if input.Service == nil {
		return nil
	}
	address, err := tunnelstore.ServiceAddressTx(ctx, tx, input.Service.ID, input.Service.Port, input.AccountID, input.HostID, input.UDPOrigin != nil || input.Origin.Scheme == "udp")
	if err != nil {
		return translate(err)
	}
	input.Origin.Address = address
	if input.UDPOrigin != nil {
		udp := *input.UDPOrigin
		udp.Address = address
		input.UDPOrigin = &udp
	}
	for _, origin := range input.origins() {
		if err := validateOrigin(origin); err != nil {
			return err
		}
	}
	return nil
}

func (input CreateRecord) serviceID() sql.NullString {
	if input.Service == nil {
		return sql.NullString{}
	}
	return nullableString(input.Service.ID)
}

// serviceStandsTx refuses to change a service's route while its owner may not share the service any more.
func serviceStandsTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel, route dbsqlc.TunnelRoute) error {
	if !route.ServiceID.Valid || route.DesiredState != DesiredActive {
		return nil
	}
	var stands bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.tunnel_service_stands($1,$2,$3,$4)`, route.ServiceID.String, tunnel.AccountID, tunnel.CreatedByHostID, route.OriginAddress).Scan(&stands); err != nil {
		return translate(err)
	}
	if !stands {
		return tunnelstore.ErrServiceUnavailable
	}
	return nil
}

// movedServiceSQL reads the live routes whose service is at another address now ($1 a tunnel, or ” for all).
const movedServiceSQL = `SELECT r.id,r.tunnel_id,t.account_id,t.created_by_host_id,a.address FROM paperboat.tunnel_routes r
 JOIN paperboat.tunnels t ON t.id=r.tunnel_id AND t.deleted_at IS NULL
 CROSS JOIN LATERAL (SELECT paperboat.tunnel_service_address(r.service_id,t.created_by_host_id,substring(r.origin_address FROM ':([0-9]{1,5})$')::integer) AS address) a
 WHERE r.service_id IS NOT NULL AND r.deleted_at IS NULL AND ($1='' OR r.tunnel_id=$1) AND a.address<>r.origin_address ORDER BY r.tunnel_id,r.id LIMIT 100`

type movedService struct{ route, tunnel, account, machine, address string }

func movedServices(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, tunnel string) (out []movedService, err error) {
	rows, err := q.Query(ctx, movedServiceSQL, tunnel)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m movedService
		if err := rows.Scan(&m.route, &m.tunnel, &m.account, &m.machine, &m.address); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// FollowServices points the tunnels of services at the address their service has now: a device got another IP. A service
// that is gone or closed to the tunnel's owner needs nothing here: the route stops serving by itself.
func (r *SQLRepository) FollowServices(ctx context.Context, actorID string) error {
	moved, err := movedServices(ctx, r.db.Pool(), "")
	if err != nil {
		return err
	}
	var failures error
	done := map[string]bool{}
	for _, m := range moved {
		if !done[m.tunnel] {
			done[m.tunnel] = true
			failures = errors.Join(failures, r.followService(ctx, m, actorID))
		}
	}
	return failures
}

func (r *SQLRepository) followService(ctx context.Context, of movedService, actorID string) error {
	return translate(r.inMachineTx(ctx, of.machine, func(ctx context.Context, tx *db.Tx) error {
		// Before the routes: their triggers lock the shared 443 names.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM tunnels WHERE id=$1 FOR UPDATE`, of.tunnel); err != nil {
			return err
		}
		moved, err := movedServices(ctx, tx, of.tunnel)
		if err != nil || len(moved) == 0 {
			return err
		}
		now := r.now().UTC()
		for _, m := range moved {
			if err := repointRouteTx(ctx, tx, m, actorID, now); err != nil {
				return err
			}
		}
		q := tx.Queries()
		tunnel, err := q.BumpTunnelGenerationForResourceV1(ctx, dbsqlc.BumpTunnelGenerationForResourceV1Params{TunnelID: of.tunnel, AccountID: of.account, Now: now})
		if err != nil {
			return err
		}
		if err := createResourceConfigGeneration(ctx, q, tunnel, actorID, now); err != nil {
			return err
		}
		return syncEngine(ctx, tx, tunnel)
	}))
}

func repointRouteTx(ctx context.Context, tx *db.Tx, m movedService, actorID string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_routes SET origin_address=$2,generation=generation+1,updated_at=$3,updated_by_actor_id=$4 WHERE id=$1`, m.route, m.address, now, actorID)
	return err
}
