//go:build linux || darwin || windows

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// directAddresses is the last known addresses of each host that stays direct: a lookup that fails now must not stop the switch.
var directAddresses struct {
	sync.Mutex
	of map[string][]netip.Addr
}

var lookupDirect = net.DefaultResolver.LookupNetIP

func addressesOf(ctx context.Context, host string) []netip.Addr {
	found, err := lookupDirect(ctx, "ip", host)
	directAddresses.Lock()
	defer directAddresses.Unlock()
	if err != nil {
		if directAddresses.of[host] == nil {
			slog.Warn("a host that stays direct could not be looked up; a connection to it opens again", "error", err)
		}
		return directAddresses.of[host]
	}
	if directAddresses.of == nil {
		directAddresses.of = map[string][]netip.Addr{}
	}
	directAddresses.of[host] = found
	return found
}

// switchToExit has the machine guard end what a program has open straight to the internet, except to this computer's networks
// and the hosts that stay direct. When the networks are not known, nothing is ended.
func switchToExit(ctx context.Context, client, server netip.AddrPort, direct []string) error {
	keep, known := lanroute.LocalPrefixes()
	if !known {
		return errors.New("this computer's networks cannot be read")
	}
	for _, host := range direct {
		looking, done := context.WithTimeout(ctx, time.Second)
		addresses := addressesOf(looking, host)
		done()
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
