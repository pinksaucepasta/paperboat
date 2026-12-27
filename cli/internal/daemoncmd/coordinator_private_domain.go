package daemoncmd

import (
	"context"
	"maps"
	"net"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// privateDomains are the domains the selected workspace's machine names work under on this computer: the server's own, and
// every other one (the workspace's, those the server's admin added) once the machine guard proved it.
type privateDomains struct {
	serving atomic.Pointer[[]string] // the one to show first at the front
	refused string                   // the last ReplacePrivateDomains error, logged once (guarded by Coordinator.mu)
	names   sshnames.Checker
}

// privateNameLeadsHere asks the resolver this computer's programs use; tests replace it.
var privateNameLeadsHere = func(ctx context.Context, name string) (bool, error) {
	return splitdns.NameLeadsHere(ctx, net.DefaultResolver, name)
}

func (d *privateDomains) served() []string {
	if domains := d.serving.Load(); domains != nil {
		return *domains
	}
	return nil
}

// followPrivateDomainsLocked hands the workspace's domains to the guard and serves each while the guard says it is proven. The
// guard's status is read every guardWatchInterval, so a new, changed or removed domain needs nothing else. c.mu held.
func (c *Coordinator) followPrivateDomainsLocked(ctx context.Context, client guardedNameClient, status machineguard.RuntimeStatus) {
	if c.names.Owner == nil || c.names.DomainsUnknown {
		return // which domains there are now is not known: what is served stays
	}
	local := c.localDomain()
	wanted := slices.DeleteFunc(slices.Clone(c.names.Domains), func(domain string) bool { return domain == local })
	slices.Sort(wanted)
	if held := slices.Sorted(maps.Keys(status.PrivateDomains)); !slices.Equal(held, wanted) {
		problem := ""
		if err := client.ReplacePrivateDomains(ctx, wanted); err != nil {
			if problem = err.Error(); problem != c.private.refused {
				diagnosticlog.TryWarn("the workspace's private access domains are not served on this computer", "error", err)
			}
		}
		c.private.refused = problem
	}
	served := slices.DeleteFunc(slices.Clone(c.names.Domains), func(domain string) bool {
		return domain != local && status.PrivateDomains[domain] != machineguard.PrivateDomainReady
	})
	if !slices.Equal(served, c.private.served()) {
		c.private.serving.Store(&served)
		c.wakeInventory() // SSH and pb name the machines after them
	}
}

// MachineDomains are the domains this computer serves, each with the names of machines and of the LAN hosts named without one
// (lanroute.ShortNames) that lead here under it. machines are the
// ones SSH names: a name that means another machine there is left out, and so is one whose DNS record leads elsewhere.
func (c *Coordinator) MachineDomains(ctx context.Context, machines []api.UserMachine) []sshnames.Domain {
	c.mu.Lock()
	owner, short, local := maps.Clone(c.names.Owner), c.shortNames, c.localDomain()
	c.mu.Unlock()
	for _, machine := range machines {
		if name := strings.ToLower(machine.Alias); owner[name] != "" && owner[name] != machine.ID {
			delete(owner, name)
		}
	}
	return c.private.names.Domains(ctx, local, c.private.served(), slices.Sorted(slices.Values(append(slices.Collect(maps.Keys(owner)), short...))), privateNameLeadsHere)
}
