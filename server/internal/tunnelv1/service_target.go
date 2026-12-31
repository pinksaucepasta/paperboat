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

// removedService stands for the name of a service that is no longer published.
const removedService = "removed-service"

func (t ServiceTarget) valid() error {
	if t.ID == "" || len(t.ID) > 128 || t.Port < 1 || t.Port > 65535 {
		return fmt.Errorf("%w: service needs an id and a port", ErrInvalidInput)
	}
	return nil
}

// here is the service's port on this machine, which stands for its address until a transaction knows that.
func (t ServiceTarget) here() string { return "localhost:" + strconv.Itoa(t.Port) }

func originPort(address string) int {
	port, _ := strconv.Atoi(address[strings.LastIndexByte(address, ':')+1:])
	return port
}

// serviceUnavailable is the health code of a tunnel whose service does not stand (refreshHealth).
const serviceUnavailable = "service_unavailable"

// atService puts the service's port in the origins, on this machine until the transaction knows the address (serviceOriginsTx),
// so a tunnel of a service is checked like any other. It starts private: only its owner opens it.
func (input *CreateTunnelRequest) atService() error {
	if input.Service == nil {
		return nil
	}
	if err := input.Service.valid(); err != nil {
		return err
	}
	address := input.Service.here()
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
	if strings.TrimSpace(input.AccessMode) == "" && input.UDPOrigin == nil && !strings.EqualFold(strings.TrimSpace(input.Origin.Scheme), "udp") {
		input.AccessMode = AccessPrivate
	}
	return nil
}

// serviceOriginsTx gives the new tunnel's origins the service's present address, when whoever makes it may share it from the machine.
func serviceOriginsTx(ctx context.Context, tx *db.Tx, input *CreateRecord, team string) error {
	if input.Service == nil {
		return nil
	}
	address, err := tunnelstore.ServiceAddressTx(ctx, tx, input.Service.ID, input.Service.Port, input.authority(), team, input.HostID, input.UDPOrigin != nil || input.Origin.Scheme == "udp")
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

// routeServiceTx gives a route's origin the present address of the service it names, when the tunnel's owner may share that from
// its machine and whoever makes the change reaches it too; a team's tunnel on the team's machine asks only the latter. The service the route has already stays as it is: servicesStandTx
// checks it before the route serves.
func routeServiceTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel, current dbsqlc.TunnelRoute, origin *RouteOriginRequest) error {
	service := origin.Service
	if service == nil {
		return nil
	}
	if current.ServiceID.String == service.ID && originPort(current.OriginAddress) == service.Port {
		origin.Address = current.OriginAddress
		return nil
	}
	accounts := []string{tunnel.AccountID}
	if scope, ok := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope); ok && scope.actor != tunnel.AccountID {
		teams, err := onTeamHostTx(ctx, tx, tunnel.ID)
		if err != nil {
			return err
		}
		if teams {
			accounts = nil
		}
		accounts = append(accounts, scope.actor)
	}
	for _, account := range accounts {
		address, err := tunnelstore.ServiceAddressTx(ctx, tx, service.ID, service.Port, account, tunnel.OwnerTeamID.String, tunnel.CreatedByHostID, origin.Scheme == "udp")
		if err != nil {
			return translate(err)
		}
		origin.Address = address
	}
	return validateOriginRequest(OriginRequest{Scheme: origin.Scheme, Address: origin.Address})
}

func (origin RouteOriginRequest) serviceID() sql.NullString {
	if origin.Service == nil {
		return sql.NullString{}
	}
	return nullableString(origin.Service.ID)
}

// ServiceNames are the names of published services by id; a removed one has none.
func (r *SQLRepository) ServiceNames(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := r.db.Pool().Query(ctx, `SELECT id,name FROM paperboat.machine_port_names WHERE id=ANY($1::text[])`, ids)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		names[id] = name
	}
	return names, translate(rows.Err())
}

func (input CreateRecord) serviceID() sql.NullString {
	if input.Service == nil {
		return sql.NullString{}
	}
	return nullableString(input.Service.ID)
}

// servicesStandTx refuses to open a tunnel's services again (or one route's) while its owner may not share them, and keeps
// them published until the change is stored.
func servicesStandTx(ctx context.Context, tx *db.Tx, tunnel, route string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM paperboat.machine_port_names n WHERE n.id IN (SELECT r.service_id FROM paperboat.tunnel_routes r
 WHERE r.tunnel_id=$1 AND r.deleted_at IS NULL AND ($2='' OR r.id=$2)) ORDER BY n.id FOR SHARE`, tunnel, route); err != nil {
		return translate(err)
	}
	var closed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_routes r CROSS JOIN LATERAL paperboat.tunnel_route_service(r.id) s
 WHERE r.tunnel_id=$1 AND r.service_id IS NOT NULL AND r.deleted_at IS NULL AND CASE WHEN $2='' THEN r.desired_state='active' ELSE r.id=$2 END AND NOT s.stands)`, tunnel, route).Scan(&closed); err != nil {
		return translate(err)
	}
	if closed {
		return tunnelstore.ErrServiceUnavailable
	}
	return nil
}

// servingServicesSQL is the live routes of services. Of the many one round takes 100 at random, so that some that fail
// never keep the others waiting.
const servingServicesSQL = ` FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id AND t.deleted_at IS NULL AND t.desired_state='active'
  AND (t.expires_at IS NULL OR t.expires_at>now()) AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=t.id AND l.end_reason IS NOT NULL)
 CROSS JOIN LATERAL paperboat.tunnel_route_service(r.id) s
 WHERE r.service_id IS NOT NULL AND r.deleted_at IS NULL AND r.desired_state='active' AND `

// movedServiceSQL reads the ones whose service is at another address now, where the tunnel may open it ($1 a tunnel, or empty for all).
const movedServiceSQL = `SELECT r.id,r.tunnel_id,t.account_id,t.created_by_host_id,s.address` + servingServicesSQL +
	`($1='' OR r.tunnel_id=$1) AND s.stands AND s.address<>r.origin_address ORDER BY random() LIMIT 100`

// turnedServiceSQL reads the ones that closed or opened since their machine was told.
const turnedServiceSQL = `SELECT r.id,r.tunnel_id,t.account_id,t.created_by_host_id,''` + servingServicesSQL +
	`($1='' OR r.tunnel_id=$1) AND s.stands=r.service_closed ORDER BY random() LIMIT 100`

type movedService struct{ route, tunnel, account, machine, address string }

func changedServices(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, query, tunnel string) (out []movedService, err error) {
	rows, err := q.Query(ctx, query, tunnel)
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

// FollowServices points the tunnels of services at the address their service has now: a device got another IP. When a
// service is gone or closed to its tunnel's owner, or open again, the machine and the edges hear it: open streams end.
func (r *SQLRepository) FollowServices(ctx context.Context, actorID string) error {
	var failures error
	for _, change := range []struct {
		query string
		apply func(context.Context, *db.Tx, []movedService, string) error
	}{{turnedServiceSQL, r.turnServicesTx}, {movedServiceSQL, r.moveServicesTx}} {
		changed, err := changedServices(ctx, r.db.Pool(), change.query, "")
		if err != nil {
			return errors.Join(failures, err)
		}
		done := map[string]bool{}
		for _, m := range changed {
			if done[m.tunnel] {
				continue
			}
			done[m.tunnel] = true
			failures = errors.Join(failures, translate(r.inMachineTx(ctx, m.machine, func(ctx context.Context, tx *db.Tx) error {
				// Before the routes: their triggers lock the shared 443 names.
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `SELECT 1 FROM tunnels WHERE id=$1 FOR UPDATE`, m.tunnel); err != nil {
					return err
				}
				routes, err := changedServices(ctx, tx, change.query, m.tunnel)
				if err != nil || len(routes) == 0 {
					return err
				}
				return change.apply(ctx, tx, routes, actorID)
			})))
		}
	}
	return failures
}

func (r *SQLRepository) turnServicesTx(ctx context.Context, tx *db.Tx, routes []movedService, _ string) error {
	of := routes[0]
	for _, m := range routes {
		if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_routes SET service_closed=NOT service_closed WHERE id=$1`, m.route); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'tunnels'),paperboat.tunnel_access_changed(ARRAY[$2::text])`, of.machine, of.tunnel); err != nil {
		return err
	}
	return RefreshHealth(ctx, tx, of.account, []string{of.tunnel}, r.now().UTC())
}

func (r *SQLRepository) moveServicesTx(ctx context.Context, tx *db.Tx, routes []movedService, actorID string) error {
	of, now := routes[0], r.now().UTC()
	for _, m := range routes {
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
}

func repointRouteTx(ctx context.Context, tx *db.Tx, m movedService, actorID string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_routes SET origin_address=$2,generation=generation+1,updated_at=$3,updated_by_actor_id=$4 WHERE id=$1`, m.route, m.address, now, actorID)
	return err
}
