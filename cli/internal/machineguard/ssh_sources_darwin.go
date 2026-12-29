//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"net/netip"
)

// SetSSHSources has the guard keep exactly these managed SSH source addresses on lo0 for this connection, until the next
// call or its close.
func (c *Client) SetSSHSources(ctx context.Context, sources []netip.Addr) error {
	addresses := make([]string, len(sources))
	for i, source := range sources {
		addresses[i] = source.String()
	}
	_, file, err := c.exchange(ctx, request{Operation: "ssh_sources", Sources: addresses})
	if file != nil {
		file.Close()
	}
	return err
}

// applySSHSources puts sources on lo0 and removes those of the set before; tests replace it. When one cannot be added
// the set before stays.
var applySSHSources = func(ctx context.Context, cfg Config, sources map[string]bool) error {
	darwinPlatform.Lock()
	defer darwinPlatform.Unlock()
	if err := darwinLoadAliases(cfg); err != nil {
		return err
	}
	if darwinPlatform.active == nil {
		darwinPlatform.active = map[string]bool{}
	}
	next, ended := sources, darwinPlatform.sources
	err := darwinEnsureSSHSourcesLocked(ctx, sources, darwinPlatform.active)
	if err != nil {
		next, ended = ended, next
	}
	darwinPlatform.sources = next
	var retired []string
	for address := range ended {
		if !next[address] {
			delete(darwinPlatform.active, address)
			if darwinPlatform.aliases[address] { // never another owner's
				retired = append(retired, address)
			}
		}
	}
	if len(retired) > 0 {
		err = errors.Join(err, darwinRetireAddresses(ctx, retired))
	}
	return err
}

// darwinEnsureSSHSourcesLocked aliases the managed SSH source addresses in use on lo0 and marks them active: macOS routes
// only configured 127/8 addresses, and the user's carrier binds them to reach sshd from one address per user.
func darwinEnsureSSHSourcesLocked(ctx context.Context, sources, active map[string]bool) error {
	for address := range sources {
		exists, err := darwinAliasPresent(address)
		if err != nil {
			return err
		}
		active[address] = true
		if exists {
			continue // ours, or another owner's: either way it routes
		}
		darwinPlatform.aliases[address] = true
		if err := darwinSaveAliases(); err != nil {
			return err
		}
		if _, err := darwinRun(ctx, "", "/sbin/ifconfig", "lo0", "alias", address, "netmask", "255.255.255.255"); err != nil {
			return err
		}
	}
	return nil
}
