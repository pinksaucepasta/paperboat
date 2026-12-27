//go:build linux

package mobile

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The server lists every domain the machines' names work under. The device answers those names itself,
// once DNS says they are nobody else's.

// machineNames are the endings of the names in workspace that lead here (local: localNames), and the first domain the server lists that this device does
// not take from it (proven), or "". checked is the network's checker that answered, nil without an answer.
func (c *Core) machineNames(ctx context.Context, s *session, workspace, domain string, local func() []string) (names sshnames.Endings, refused string, checked *sshnames.Checker) {
	c.mu.Lock()
	checker := c.names
	c.mu.Unlock()
	client, err := c.unscopedClient(s)
	if err != nil {
		return names, "", nil
	}
	page, err := client.ListWorkspaces(ctx)
	if err != nil {
		return names, "", nil
	}
	names, _ = sshnames.New(domain, []string{domain}) // no names without a domain
	for _, item := range page.Items {
		if item.ID == workspace {
			var allowed []string
			for _, other := range item.MachineDomains {
				if other == domain || domain != "" && c.proven(ctx, client, other) {
					allowed = append(allowed, other)
				} else if refused == "" {
					refused = other
				}
			}
			answered := checker.Domains(ctx, domain, allowed, local(), func(ctx context.Context, host string) (bool, error) {
				if ours, err := client.CheckPrivateName(ctx, host); err != nil || !ours {
					return false, err
				}
				return c.leadsHere(ctx, host)
			})
			c.mu.Lock()
			moved := c.names != checker
			c.mu.Unlock()
			if moved { // these are the last network's answers
				return names, "", nil
			}
			return names.WithDomains(answered), refused, checker
		}
	}
	return names, "", checker
}

// proven reports whether domain passed the check computers make before they answer names under it and sign for them (privatedomain):
// public DNS and the server agree that it is a workspace's, so the server's word alone gives it no other site's names.
func (c *Core) proven(ctx context.Context, client *api.Client, domain string) bool {
	if clean, err := splitdns.NormalizeBrowserDomain(domain); err != nil || clean != domain {
		return false
	}
	key := c.issuer + " " + domain
	c.mu.Lock()
	proof := c.proofs[key]
	if proof == nil {
		proof = &privatedomain.Proof{}
		c.proofs[key] = proof
	}
	due := proof.Due(time.Now(), privatedomain.Retry)
	c.mu.Unlock()
	var ok bool
	var err error
	if due {
		ok, err = privatedomain.Check(ctx, client.CheckPrivateName, domain)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if due && ctx.Err() == nil {
		proof.Record(ok, err, time.Now(), privatedomain.Grace)
	}
	return proof.State() == privatedomain.Ready
}

// leadsHere asks the network's own DNS servers in turn, as computers ask theirs: a company's internal wiki.<domain> stays the
// company's when a machine is named wiki. A later server's answer counts until the next check only: the first knows the company's hosts.
func (c *Core) leadsHere(ctx context.Context, host string) (bool, error) {
	err := errors.New("this network's DNS servers are not known yet")
	for i, server := range c.upstreamDNS() {
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, server)
		}}
		ours, asked := func() (bool, error) {
			ctx, cancel := context.WithTimeout(ctx, dnsUDPWait)
			defer cancel()
			return splitdns.NameLeadsHere(ctx, resolver, host)
		}()
		if asked == nil && i > 0 {
			return ours, sshnames.ErrAskAgain
		}
		if asked == nil {
			return ours, nil
		}
		err = asked
	}
	return false, err
}

// localNames are the names of the machines and the short ones of services, each once. A phone has none.
func localNames(machines []api.UserMachine, services []api.MachineServicesMachine) []string {
	var names []string
	owner := map[string]string{}
	for _, m := range machines {
		if m.Phone == nil {
			names = append(names, strings.ToLower(m.Alias))
			owner[strings.ToLower(m.Alias)] = m.ID
		}
	}
	names = slices.AppendSeq(names, slices.Values(lanroute.ShortNames(services, lanroute.Names(services, owner, map[string]bool(nil), ""), owner, map[string]bool(nil))))
	slices.Sort(names)
	return slices.Compact(names)
}

// setNames takes the names read with a listing of workspace generation scope (see set). Without an answer (checked is nil) the last
// ones stand.
func (i *inventory) setNames(scope uint64, names sshnames.Endings, refused string, checked *sshnames.Checker) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if checked != nil && scope == i.scope && names.Canonical() == i.domain {
		i.names, i.refused, i.checked = names, refused, checked
	}
}

// keepNamesOf drops the names under the other domains unless checked, the current network's checker, answered for them: another
// network can have a host of its own by one. The deployment's domain has machines only.
func (i *inventory) keepNamesOf(checked *sshnames.Checker) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.checked != checked {
		i.names = i.names.Without(func(string) bool { return true })
	}
}

func (i *inventory) endings() sshnames.Endings {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.names
}

func (i *inventory) refusedDomain() string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.refused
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
