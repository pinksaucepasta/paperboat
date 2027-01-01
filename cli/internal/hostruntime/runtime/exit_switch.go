//go:build linux || darwin || windows

package runtime

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// switchToExit has the machine guard end what a program has open straight to the internet, except to this computer's networks
// and the hosts that stay direct. When those are not known, nothing is ended.
func switchToExit(ctx context.Context, client, server netip.AddrPort, direct []string) error {
	keep, known := lanroute.LocalPrefixes()
	if !known {
		return errors.New("this computer's networks cannot be read")
	}
	for _, host := range direct {
		addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return err
		}
		for _, address := range addresses {
			address = address.Unmap()
			keep = append(keep, netip.PrefixFrom(address, address.BitLen()))
		}
	}
	guard, err := machineguard.Connect(ctx, "")
	if err != nil {
		return err
	}
	defer guard.Close()
	return guard.SwitchReader(ctx, client, server, keep)
}
