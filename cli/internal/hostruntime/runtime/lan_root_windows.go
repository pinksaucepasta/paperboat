package runtime

import (
	"context"
	"net"
	"net/netip"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

// Windows keeps no program from its own network the way macOS does: this process scans and connects by itself.
var (
	scanLAN = lanscan.Scan
	wakeLAN = lanscan.Wake
	macOf   = lanscan.Lookup
	dialLAN = (&net.Dialer{}).DialContext
)

// sweepLAN checks ports of one device (lanscan.SweepPorts).
func sweepLAN(ctx context.Context, addr netip.Addr, ports []int, parallel, perSecond int) ([]int, error) {
	return lanscan.SweepPorts(ctx, dialLAN, addr, ports, parallel, perSecond), nil
}
