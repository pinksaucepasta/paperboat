package tunnelv1

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// publicPortProtocol reports whether a route of protocol has a public port of its own.
func publicPortProtocol(protocol string) bool { return protocol == "tcp" || protocol == "udp" }

// checkPublicPortLimit refuses one more public port over the plan. The other protocol on a port the tunnel already
// serves is not one more: it gets the same number (CreateTunnelRouteV1).
func checkPublicPortLimit(ctx context.Context, tx *db.Tx, account string, tunnel dbsqlc.Tunnel, protocol string) error {
	if !publicPortProtocol(protocol) {
		return nil
	}
	var serves bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnel_routes WHERE tunnel_id=$1 AND protocol IN ('tcp','udp') AND protocol<>$2
 AND desired_state='active' AND deleted_at IS NULL)`, tunnel.ID, protocol).Scan(&serves); err != nil || serves {
		return err
	}
	return planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: account, Team: tunnel.OwnerTeamID.String}, planlimits.PublicTCP)
}

// ErrAbusedService is a UDP target that needs its owner's confirmation (udpflow.AbusedService); the error text is the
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
	if warning := udpflow.AbusedService(address); warning != "" {
		return abusedServiceError{warning}
	}
	return nil
}
