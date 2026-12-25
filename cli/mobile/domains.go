//go:build linux

package mobile

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The server lists every domain the machines' names work under. The device answers those names itself,
// once DNS says they are nobody else's.

// machineNames are the endings of the machines' names in workspace, and the first domain the server lists that this device does
// not take from it (domainAllowed), or "". Without an answer from the server the last ones stand.
func (c *Core) machineNames(ctx context.Context, s *session, workspace, domain string, machines []api.UserMachine) (names sshnames.Endings, refused string) {
	client, err := c.unscopedClient(s)
	if err != nil {
		return c.inventory.lastNames()
	}
	page, err := client.ListWorkspaces(ctx)
	if err != nil {
		return c.inventory.lastNames()
	}
	names, _ = sshnames.New(domain, []string{domain}) // no names without a domain
	for _, item := range page.Items {
		if item.ID == workspace {
			var allowed []string
			for _, other := range item.MachineDomains {
				if other == domain || c.domainAllowed(other) {
					allowed = append(allowed, other)
				} else if refused == "" {
					refused = other
				}
			}
			c.mu.Lock()
			checker := c.names
			c.mu.Unlock()
			checked := checker.Domains(ctx, domain, allowed, aliases(machines), func(ctx context.Context, host string) (bool, error) {
				if ours, err := client.CheckPrivateName(ctx, host); err != nil || !ours {
					return false, err
				}
				return c.leadsHere(ctx, host)
			})
			c.mu.Lock()
			moved := c.names != checker
			c.mu.Unlock()
			if moved { // these are the last network's answers
				return c.inventory.lastNames()
			}
			return names.WithDomains(checked), refused
		}
	}
	return names, ""
}

// leadsHere asks the network's own DNS servers in turn, as computers ask theirs: a company's internal wiki.<domain> stays the
// company's when a machine is named wiki.
func (c *Core) leadsHere(ctx context.Context, host string) (bool, error) {
	err := errors.New("this network's DNS servers are not known yet")
	for _, server := range c.upstreamDNS() {
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, server)
		}}
		ours, asked := func() (bool, error) {
			ctx, cancel := context.WithTimeout(ctx, dnsUDPWait)
			defer cancel()
			return splitdns.NameLeadsHere(ctx, resolver, host)
		}()
		if asked == nil {
			return ours, nil
		}
		err = asked
	}
	return false, err
}

// aliases are the machines' names, each once. A phone has none.
func aliases(machines []api.UserMachine) []string {
	var names []string
	for _, m := range machines {
		if m.Phone == nil {
			names = append(names, strings.ToLower(m.Alias))
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// setNames takes the names read with a listing of workspace generation scope (see set).
func (i *inventory) setNames(scope uint64, names sshnames.Endings, refused string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if scope == i.scope && names.Canonical() == i.domain {
		i.names, i.refused = names, refused
	}
}

func (i *inventory) endings() sshnames.Endings {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.names
}

func (i *inventory) lastNames() (sshnames.Endings, string) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.names, i.refused
}

func (i *inventory) domains() []string {
	var domains []string
	for _, domain := range i.endings().Domains() {
		domains = append(domains, domain.Name)
	}
	return domains
}

// localDomains are the domains whose every name is a machine or its service: under the others, which have a website's names too,
// only the machines themselves.
func (i *inventory) localDomains() []string {
	names, domains := i.endings(), []string{}
	for _, domain := range names.Domains() {
		if domain.Name == names.Canonical() {
			domains = append(domains, domain.Name)
		}
		for _, machine := range domain.Machines {
			domains = append(domains, machine+"."+domain.Name)
		}
	}
	return domains
}

// canonical is name under the deployment's domain, as the inventory and the routes know it.
func (i *inventory) canonical(name string) string {
	names := i.endings()
	if labels, ok := names.Cut(name); ok {
		return labels + "." + names.Canonical()
	}
	return name
}

type shownNames struct{ sshnames.Endings }

// show puts a machine row's names under the shown domain.
func (n shownNames) show(row map[string]any) {
	if host, ok := row["dnsName"].(string); ok {
		row["dnsName"] = n.BrowserHost(host)
	}
	services, _ := row["services"].([]map[string]any)
	for _, service := range services {
		if host, ok := service["host"].(string); ok {
			service["host"] = n.BrowserHost(host)
		}
	}
}
