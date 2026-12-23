//go:build linux

package mobile

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// A workspace's own domain is a second ending of its machines' names. The device answers those names itself, so they need no DNS
// record; https needs the certificate for that domain installed, as for the deployment's.

// ownName is the server's answer about <alias>.<own domain>: ours unless it has a public record of its own.
type ownName struct {
	ours bool
	at   time.Time
}

const (
	ownNameChecked = 12 * time.Hour
	ownNameRetry   = 5 * time.Minute
	ownNamesBudget = 5 * time.Second
	ownNamesAtOnce = 8
)

// localNames are the endings of the machines' names in workspace. Without an answer from the server the last ones stand.
func (c *Core) localNames(ctx context.Context, s *session, workspace, domain string, machines []api.UserMachine) sshnames.Endings {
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
		if item.ID == workspace && item.PrivateDomainReady && c.domainAllowed(item.PrivateDomain) {
			return names.WithOwn(item.PrivateDomain, c.ownNames(ctx, client, item.PrivateDomain, machines))
		}
	}
	return names
}

// ownNames leaves out a machine whose name has a public record of its own under domain (www.<domain>): that is a website, and a
// machine must not take its place.
func (c *Core) ownNames(ctx context.Context, client *api.Client, domain string, machines []api.UserMachine) []string {
	ctx, cancel := context.WithTimeout(ctx, ownNamesBudget)
	defer cancel()
	c.ownMu.Lock()
	defer c.ownMu.Unlock()
	known := make(map[string]ownName, len(machines))
	var lock sync.Mutex
	var wait sync.WaitGroup
	slots := make(chan struct{}, ownNamesAtOnce)
	for _, m := range machines {
		alias := strings.ToLower(m.Alias)
		host := alias + "." + domain
		last := c.ownChecked[host]
		keep := ownNameRetry
		if last.ours {
			keep = ownNameChecked
		}
		lock.Lock()
		_, twice := known[host]
		known[host] = last
		lock.Unlock()
		if twice || m.Phone != nil || time.Since(last.at) < keep {
			continue
		}
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ours, err := client.CheckPrivateName(ctx, host); err == nil {
				lock.Lock()
				known[host] = ownName{ours: ours, at: time.Now()}
				lock.Unlock()
			}
		})
	}
	wait.Wait()
	c.ownChecked = known
	var names []string
	for host, name := range known {
		if name.ours {
			names = append(names, strings.TrimSuffix(host, "."+domain))
		}
	}
	return names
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

func (i *inventory) ownDomain() string {
	domain, _ := i.endings().Own()
	return domain
}

// shownDomain is the domain the app shows names under: the workspace's own when it has one.
func (i *inventory) shownDomain() string {
	if own := i.ownDomain(); own != "" {
		return own
	}
	return i.localDomain()
}

// localDomains are the domains whose every name is a machine or its service: under the workspace's own domain, which has a website's
// names too, only the machines themselves.
func (i *inventory) localDomains() []string {
	domains := []string{}
	if domain := i.localDomain(); domain != "" {
		domains = append(domains, domain)
	}
	own, machines := i.endings().Own()
	for _, machine := range machines {
		domains = append(domains, machine+"."+own)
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

// showOwn puts a machine row's names under the workspace's own domain.
func (n shownNames) showOwn(row map[string]any) {
	if host, ok := row["dnsName"].(string); ok {
		row["dnsName"] = n.OwnHost(host)
	}
	services, _ := row["services"].([]map[string]any)
	for _, service := range services {
		if host, ok := service["host"].(string); ok {
			service["host"] = n.OwnHost(host)
		}
	}
}
