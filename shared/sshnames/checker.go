package sshnames

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Checker remembers which machine names work under the machines' other domains. A name with a DNS record of its own (www) is
// somebody's website, and a machine must not take its place.
type Checker struct {
	mu    sync.Mutex
	names map[string]checkedName // <machine>.<domain>
}

type checkedName struct {
	ours bool
	at   time.Time
}

// ErrAskAgain comes with an answer that counts only until the next call.
var ErrAskAgain = errors.New("the answer is asked for again")

// A name that is a machine's is asked about again after checkedOurs, any other after checkedOther.
const (
	checkedOurs  = 12 * time.Hour
	checkedOther = 5 * time.Minute
	checkBudget  = 5 * time.Second
	checksAtOnce = 8
)

// Domains is domains with the machines each is an ending for: those of machines whose name there is ours. Without an answer the
// last one stands. canonical holds for every name and is not asked about.
func (c *Checker) Domains(ctx context.Context, canonical string, domains, machines []string, ours func(ctx context.Context, host string) (bool, error)) []Domain {
	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	known := make(map[string]checkedName, len(domains)*len(machines)) // names no longer asked for are forgotten
	var lock sync.Mutex
	var wait sync.WaitGroup
	slots := make(chan struct{}, checksAtOnce)
	for _, domain := range domains {
		if domain == canonical {
			continue
		}
		for _, machine := range machines {
			host := machine + "." + domain
			last := c.names[host]
			keep := checkedOther
			if last.ours {
				keep = checkedOurs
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
				yes, err := ours(ctx, host)
				answer := checkedName{ours: yes}
				if err == nil {
					answer.at = time.Now()
				}
				if err == nil || errors.Is(err, ErrAskAgain) {
					lock.Lock()
					known[host] = answer
					lock.Unlock()
				}
			})
		}
	}
	wait.Wait()
	c.names = known
	out := make([]Domain, 0, len(domains))
	for _, domain := range domains {
		named := Domain{Name: domain}
		for _, machine := range machines {
			if known[machine+"."+domain].ours {
				named.Machines = append(named.Machines, machine)
			}
		}
		out = append(out, named)
	}
	return out
}
