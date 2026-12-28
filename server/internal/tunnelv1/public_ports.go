package tunnelv1

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// publicPortProtocol reports whether a route of protocol has a public port of its own.
func publicPortProtocol(protocol string) bool { return protocol == "tcp" || protocol == "udp" }

// checkPublicPortLimit refuses a route of protocol that makes one more tunnel with public TCP or UDP than the plan has.
func checkPublicPortLimit(ctx context.Context, tx *db.Tx, scope planlimits.Scope, tunnelID, protocol string) error {
	if !publicPortProtocol(protocol) {
		return nil
	}
	return planlimits.CheckRawTunnelTx(ctx, tx, scope, tunnelID)
}

// EntryRegion is where visitors of a tunnel's public TCP and UDP ports come in.
type EntryRegion struct {
	tunnelshared.Region
	// host is the host of the tunnel's public ports, <host>:<port>: a region's name under Paperboat's domain or the workspace's own.
	host string
}

// EntryRegions reads the entry region of each tunnel that has public TCP or UDP ports.
func EntryRegions(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, tunnelIDs []string) (map[string]EntryRegion, error) {
	rows, err := q.Query(ctx, `SELECT t.id,e.id,e.host,e.name,e.online FROM unnest($1::text[]) t(id) CROSS JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e`, tunnelIDs)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	regions := make(map[string]EntryRegion, len(tunnelIDs))
	for rows.Next() {
		var id string
		var region EntryRegion
		if err := rows.Scan(&id, &region.ID, &region.host, &region.Name, &region.Online); err != nil {
			return nil, translate(err)
		}
		regions[id] = region
	}
	return regions, translate(rows.Err())
}

// EntryRegion is EntryRegions for one tunnel; the zero value when it has none.
func (r *SQLRepository) EntryRegion(ctx context.Context, tunnelID string) (EntryRegion, error) {
	regions, err := EntryRegions(ctx, r.db.Pool(), []string{tunnelID})
	return regions[tunnelID], err
}

// ErrRegionChoice refuses the entry region a create request names; the error text says why, for the user.
var ErrRegionChoice = errors.New("the region cannot be chosen")

type regionChoiceError struct{ message string }

func (e regionChoiceError) Error() string { return e.message }
func (e regionChoiceError) Unwrap() error { return ErrRegionChoice }

// ErrRegionHostname refuses a web name that is a region's under the owner's domain; the error text says why, for the user.
var ErrRegionHostname = errors.New("the hostname is a region's")

type regionHostnameError struct{ message string }

func (e regionHostnameError) Error() string { return e.message }
func (e regionHostnameError) Unwrap() error { return ErrRegionHostname }

// ErrOwnDomainRequired refuses a TCP or UDP tunnel on own nodes that has no node or domain there to be at; the error text says what to do, for the user.
var ErrOwnDomainRequired = errors.New("a domain of the workspace is required")

type ownDomainError struct{ message string }

func (e ownDomainError) Error() string { return e.message }
func (e ownDomainError) Unwrap() error { return ErrOwnDomainRequired }

// checkRegionProtocol refuses a chosen region for anything without a public port of its own.
func checkRegionProtocol(region, protocol string) error {
	if region != "" && !publicPortProtocol(protocol) {
		return regionChoiceError{"A region can be chosen for public TCP and UDP tunnels only."}
	}
	return nil
}

// checkAddressChoice refuses what does not fit the kind of address: a port is at its region's name, a web app at a name of its own.
func checkAddressChoice(input CreateTunnelRequest, protocol string) error {
	if input.Subdomain != "" && publicPortProtocol(protocol) {
		return ErrAddressUnavailable
	}
	return checkRegionProtocol(input.Region, protocol)
}

// chooseEntryRegionTx makes region, an id or exact name of one of the two own regions a person picked for the workspace, the tunnel's
// entry before its first public port is claimed there. Empty leaves the default, the closer region (tunnel_port_pools_v1).
func chooseEntryRegionTx(ctx context.Context, tx *db.Tx, tunnelID, region string) error {
	if region == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT r.id,r.name,coalesce(e.id,''),coalesce(e.name,'') FROM paperboat.tunnels t
CROSS JOIN LATERAL paperboat.pickable_tunnel_regions_v1(CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END,coalesce(t.owner_team_id,t.account_id)) r
LEFT JOIN LATERAL paperboat.tunnel_entry_v1(t.id) e ON true WHERE t.id=$1 ORDER BY r.rank`, tunnelID)
	if err != nil {
		return translate(err)
	}
	defer rows.Close()
	var ids, names, matches []string
	var current, currentName string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name, &current, &currentName); err != nil {
			return translate(err)
		}
		ids, names = append(ids, id), append(names, name)
		if name == region {
			matches = append(matches, id)
		}
	}
	if err := rows.Err(); err != nil {
		return translate(err)
	}
	if slices.Contains(ids, region) {
		matches = []string{region}
	}
	switch {
	case len(ids) == 0:
		return regionChoiceError{"The region of this tunnel is chosen automatically: the closer of the workspace's two. A region can be named only when the workspace uses two regions of its own nodes that were picked by hand."}
	case len(matches) == 0:
		return regionChoiceError{"No region this workspace uses is called " + strconv.Quote(region) + ". Choose one of: " + strings.Join(names, ", ") + "."}
	case len(matches) > 1:
		return regionChoiceError{"Several of your regions are called " + strconv.Quote(region) + ". Name one by its id: " + strings.Join(matches, ", ") + "."}
	case current != "" && current != matches[0]:
		return regionChoiceError{"This tunnel's TCP and UDP ports are in " + currentName + ". Create another tunnel to use a different region."}
	}
	if _, err = tx.Exec(ctx, `UPDATE paperboat.tunnels SET entry_region=$2 WHERE id=$1`, tunnelID, matches[0]); err != nil {
		return translate(err)
	}
	// Ports it already has go with it, such as those of a member who left the team and came back.
	_, err = tx.Exec(ctx, `SELECT paperboat.move_public_ports_v1(t.id,CASE WHEN t.owner_team_id IS NULL THEN 'account:'||t.account_id ELSE 'team:'||t.owner_team_id END,
 paperboat.tunnel_port_pools_v1(t.id)) FROM paperboat.tunnels t WHERE t.id=$1`, tunnelID)
	return translate(err)
}

// ErrPortHostname refuses a name on the owner's domain for a public TCP or UDP port; the error text says where the port is reached.
var ErrPortHostname = errors.New("a public port has no name of its own")

type portHostnameError struct{ message string }

func (e portHostnameError) Error() string { return e.message }
func (e portHostnameError) Unwrap() error { return ErrPortHostname }

// refusePortNameTx is why a public TCP or UDP route takes no name: its region's address is the only one.
func refusePortNameTx(ctx context.Context, tx *db.Tx, route dbsqlc.TunnelRoute) error {
	var host string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT e.host FROM paperboat.tunnel_entry_v1($1) e),'')`, route.TunnelID).Scan(&host); err != nil {
		return translate(err)
	}
	message := "A name on your domain is for websites. A TCP or UDP port is reached at its region's address"
	if host != "" {
		message += ": " + net.JoinHostPort(host, strconv.Itoa(int(route.PublicTcpPort.Int32)))
	}
	return portHostnameError{message + "."}
}

// ErrAbusedService is a UDP target that needs its owner's confirmation (tunnelrouterules.AbusedService); the error text is the
// warning itself.
var ErrAbusedService = errors.New("the target needs a confirmation")

type abusedServiceError struct{ warning string }

func (e abusedServiceError) Error() string { return e.warning }
func (e abusedServiceError) Unwrap() error { return ErrAbusedService }

// checkAbusedService asks for the owner's confirmation before a service attackers bounce floods off gets a public address.
func checkAbusedService(scheme, address string, acknowledged bool) error {
	if scheme != "udp" || acknowledged {
		return nil
	}
	if warning := tunnelrouterules.AbusedService(address); warning != "" {
		return abusedServiceError{warning}
	}
	return nil
}
