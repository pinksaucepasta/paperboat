//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"net/netip"
	"slices"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// sshSourceAddress reports one of the managed SSH source addresses (wire.LoopbackSources).
func sshSourceAddress(address string) bool {
	parsed, err := netip.ParseAddr(address)
	return err == nil && slices.Contains(wire.LoopbackSources(), parsed)
}

// setSSHSources makes addresses the managed SSH sources conn needs on this computer; they go when no connection names
// them any more. Registry lock held.
func (g *guardServer) setSSHSources(ctx context.Context, conn controlConn, addresses []string) error {
	if len(addresses) > len(wire.LoopbackSources()) {
		return errors.New("too many managed SSH source addresses")
	}
	wanted := map[string]bool{}
	for _, address := range addresses {
		if !sshSourceAddress(address) {
			return errors.New("invalid managed SSH source address")
		}
		wanted[address] = true
	}
	for other, held := range g.sshSources {
		if other != conn {
			for _, address := range held {
				wanted[address] = true
			}
		}
	}
	if err := applySSHSources(ctx, g.cfg, wanted); err != nil {
		return err
	}
	if g.sshSources == nil {
		g.sshSources = map[controlConn][]string{}
	}
	g.sshSources[conn] = addresses
	return nil
}
