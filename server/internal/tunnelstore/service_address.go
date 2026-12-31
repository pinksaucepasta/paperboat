package tunnelstore

import (
	"context"
	"errors"
	"net"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// ErrServiceUnavailable and ErrServiceTCPOnly are for the person who asked for a tunnel of a published service.
var (
	ErrServiceUnavailable = errors.New("This machine doesn't publish that app or device, or you can't reach it on this port. A tunnel is made on the machine that publishes it.")
	ErrServiceTCPOnly     = errors.New("This app is one TCP port of a device. Create the tunnel on the device itself to share a UDP port.")
)

// ServiceAddressTx is where a published service of machine is now for one port, when actor (an account, or a team's
// machine for its team) may share it from there in the workspace team ("" for Personal)
// (paperboat.tunnel_service_offered), locked until the tunnel that opens it is stored.
func ServiceAddressTx(ctx context.Context, tx *db.Tx, service string, port int, actor, team, machine string, udp bool) (address string, err error) {
	var kind string
	err = tx.QueryRow(ctx, `SELECT a.address,n.kind FROM paperboat.machine_port_names n
 CROSS JOIN LATERAL (SELECT paperboat.tunnel_service_address(n.id,$2,$3) AS address) a
 WHERE n.id=$1 AND paperboat.tunnel_service_offered(n.id,$4,NULLIF($5,''),$2,a.address) FOR SHARE OF n`, service, machine, port, actor, team).Scan(&address, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrServiceUnavailable
	}
	if err == nil && udp && kind == machineservices.KindHostPort {
		return "", ErrServiceTCPOnly
	}
	if err == nil && !connectorprotocol.OriginHostIsLoopback(address) && !connectorprotocol.ServiceOriginAllowed(service, address) {
		return "", ErrServiceUnavailable
	}
	return address, err
}

// leaseServiceAddressTx is ServiceAddressTx for a temporary tunnel, whose TargetAddress carries only the service's port.
func leaseServiceAddressTx(ctx context.Context, tx *db.Tx, input CreateTunnelLeaseV1Input, team string) (string, error) {
	_, text, err := net.SplitHostPort(input.TargetAddress)
	if err != nil {
		return "", ErrInvalidInput
	}
	port, err := strconv.Atoi(text)
	if err != nil {
		return "", ErrInvalidInput
	}
	return ServiceAddressTx(ctx, tx, input.ServiceID, port, input.authority(), team, input.OwnerMachineID, false)
}
