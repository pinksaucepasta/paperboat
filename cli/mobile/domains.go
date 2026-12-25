//go:build linux

package mobile

import (
	"context"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The server lists every domain the machines' names work under. The device answers those names itself, so they need no DNS record.

// machineNames are the endings of the machines' names in workspace. Without an answer from the server the last ones stand.
func (c *Core) machineNames(ctx context.Context, s *session, workspace, domain string, machines []api.UserMachine) sshnames.Endings {
	last := c.inventory.endings()
	client, err := c.unscopedClient(s)
	if err != nil {
		return last
	}
	page, err := client.ListWorkspaces(ctx)
	if err != nil {
		return last
	}
	names, _ := sshnames.New(domain, []string{domain}) // no names without a domain
	for _, item := range page.Items {
		if item.ID == workspace {
			allowed := slices.DeleteFunc(item.MachineDomains, func(other string) bool { return other != domain && !c.domainAllowed(other) })
			return names.WithDomains(c.names.Domains(ctx, domain, allowed, aliases(machines), client.CheckPrivateName))
		}
	}
	return names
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
func (i *inventory) setNames(scope uint64, names sshnames.Endings) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if scope == i.scope && names.Canonical() == i.domain {
		i.names = names
	}
}

func (i *inventory) endings() sshnames.Endings {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.names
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
