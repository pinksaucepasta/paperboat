package tunnelv1

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

// publicPortProtocol reports whether a route of protocol has a public port of its own.
func publicPortProtocol(protocol string) bool { return protocol == "tcp" || protocol == "udp" }

// checkPublicPortLimit refuses one more public TCP, or public UDP, tunnel over the plan.
func checkPublicPortLimit(ctx context.Context, tx *db.Tx, scope planlimits.Scope, protocol string) error {
	switch protocol {
	case "tcp":
		return planlimits.CheckTx(ctx, tx, scope, planlimits.PublicTCP)
	case "udp":
		return planlimits.CheckTx(ctx, tx, scope, planlimits.PublicUDP)
	}
	return nil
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
