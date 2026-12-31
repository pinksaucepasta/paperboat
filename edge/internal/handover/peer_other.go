//go:build !linux

package handover

import (
	"fmt"
	"net"
)

// supported is false: an edge started here (a developer's Mac) begins fresh and offers no handover.
const supported = false

// requirePeerUID cannot verify a peer here, so no handover happens (the edge runs on Linux).
func requirePeerUID(*net.UnixConn, int) error {
	return fmt.Errorf("%w: peer credentials are unavailable on this platform", ErrHandover)
}
