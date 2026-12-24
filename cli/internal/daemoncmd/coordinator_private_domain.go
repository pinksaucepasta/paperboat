package daemoncmd

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// privateDomain is the selected workspace's own domain on this computer: a second ending of the local names, served once the
// machine guard proved it.
type privateDomain struct {
	serving atomic.Pointer[string]
	refused string // the last ReplacePrivateDomains error, logged once (guarded by Coordinator.mu)

	mu    sync.Mutex
	names map[string]privateName // <machine>.<domain>
}

type privateName struct {
	here bool // DNS leads to this computer
	at   time.Time
}

// A machine name that leads here is asked about again after privateNameHere, any other after privateNameElsewhere.
const (
	privateNameHere      = 12 * time.Hour
	privateNameElsewhere = 5 * time.Minute
	privateNamesBudget   = 3 * time.Second
	privateNamesAtOnce   = 16
)

// privateNameLeadsHere is machineguard.NameLeadsHere; tests replace it.
var privateNameLeadsHere = machineguard.NameLeadsHere

func (d *privateDomain) served() string {
	if domain := d.serving.Load(); domain != nil {
		return *domain
	}
	return ""
}

// followPrivateDomainLocked hands the workspace's own domain to the guard and serves it while the guard says it is proven. The
// guard's status is read every guardWatchInterval, so a new, changed or removed domain needs nothing else. c.mu held.
func (c *Coordinator) followPrivateDomainLocked(ctx context.Context, client guardedNameClient, status machineguard.RuntimeStatus) {
	if c.names.Owner == nil || c.names.DomainUnknown {
		return // which domain it is now is not known: what is served stays
	}
	var wanted []string
	if c.names.Domain != "" {
		wanted = []string{c.names.Domain}
	}
	served := ""
	if held := slices.Sorted(maps.Keys(status.PrivateDomains)); !slices.Equal(held, wanted) {
		problem := ""
		if err := client.ReplacePrivateDomains(ctx, wanted); err != nil {
			if problem = err.Error(); problem != c.private.refused {
				diagnosticlog.TryWarn("the workspace's own domain is not served on this computer", "error", err)
			}
		}
		c.private.refused = problem
	} else if len(wanted) == 1 && status.PrivateDomains[wanted[0]] == machineguard.PrivateDomainReady {
		served = wanted[0]
	}
	if served != c.private.served() {
		c.private.serving.Store(&served)
		c.wakeInventory() // SSH and pb name the machines after it
	}
}

// OwnNames is the workspace's own domain while this computer serves it, and which machine names lead here under it. machines are
// the ones SSH names: a name that means another machine there is left out, and so is one whose DNS record leads elsewhere.
func (c *Coordinator) OwnNames(ctx context.Context, machines []api.UserMachine) (domain string, names []string) {
	if domain = c.private.served(); domain == "" {
		return "", nil
	}
	c.mu.Lock()
	owner := maps.Clone(c.names.Owner)
	c.mu.Unlock()
	for _, machine := range machines {
		if name := strings.ToLower(machine.Alias); owner[name] != "" && owner[name] != machine.ID {
			delete(owner, name)
		}
	}
	return domain, c.private.leadHere(ctx, domain, slices.Sorted(maps.Keys(owner)))
}

// leadHere is the names whose DNS record under domain is this computer, by its own resolver. Without an answer the last one stands.
func (d *privateDomain) leadHere(ctx context.Context, domain string, names []string) []string {
	ctx, cancel := context.WithTimeout(ctx, privateNamesBudget)
	defer cancel()
	d.mu.Lock()
	defer d.mu.Unlock()
	known := make(map[string]privateName, len(names)) // names no longer asked for are forgotten
	var lock sync.Mutex
	var wait sync.WaitGroup
	slots := make(chan struct{}, privateNamesAtOnce)
	for _, name := range names {
		host := name + "." + domain
		last := d.names[host]
		keep := privateNameElsewhere
		if last.here {
			keep = privateNameHere
		}
		lock.Lock()
		known[host] = last
		lock.Unlock()
		if time.Since(last.at) < keep {
			continue
		}
		wait.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if here, err := privateNameLeadsHere(ctx, host); err == nil {
				lock.Lock()
				known[host] = privateName{here, time.Now()}
				lock.Unlock()
			}
		})
	}
	wait.Wait()
	d.names = known
	return slices.DeleteFunc(names, func(name string) bool { return !known[name+"."+domain].here })
}
