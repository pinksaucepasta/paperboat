package edgehttp

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/relayshare"
	"golang.org/x/time/rate"
)

// throttledRoute is one hostname's pacer: the token bucket its workspace's routes share on this edge.
type throttledRoute struct {
	bytes    *throttleBucket
	resetsAt time.Time
}

// throttleBucket is a token bucket that counts what is asked of it, and the part it held back, for Demand.
type throttleBucket struct {
	*rate.Limiter
	offered, held atomic.Int64
}

func (b *throttleBucket) count(n int, held bool) {
	b.offered.Add(int64(n))
	if held {
		b.held.Add(int64(n))
	}
}

// allow takes n bytes without waiting, or refuses them.
func (b *throttleBucket) allow(now time.Time, n int) bool {
	allowed := b.AllowN(now, n)
	b.count(n, !allowed)
	return allowed
}

// Throttles slows the routes of workspaces that used their fair-use bandwidth. One token bucket per
// workspace is shared by all its routes on this edge (Tailscale's DERP applies one per client the same way:
// derpserver.go rateLimit, x/time/rate, waiting rather than dropping); it shapes and never refuses.
// Full speed resumes when the server stops listing the workspace or at its reset time, whichever is first.
type Throttles struct {
	mu         sync.Mutex
	workspaces map[string]*throttleBucket
	byHost     atomic.Pointer[map[string]throttledRoute]
	demand     map[string]relayshare.Demand // of the time before measured
	measured   time.Time
}

func newThrottles() *Throttles { return &Throttles{workspaces: make(map[string]*throttleBucket)} }

const terminalBucket = "terminal:" // before the workspace

// maxDemands bounds a report; the server gives each edge an even share of the speed of a workspace that is not in it.
const maxDemands = 256

// Demand is what each throttled workspace asked of this edge a second since the last call, and what was held back: the server
// divides the workspace's speed among its edges by it. Calls less than a second apart get the same answer.
func (t *Throttles) Demand(now time.Time) map[string]relayshare.Demand {
	t.mu.Lock()
	defer t.mu.Unlock()
	elapsed := now.Sub(t.measured).Seconds()
	if elapsed < 1 {
		return t.demand
	}
	t.measured, t.demand = now, make(map[string]relayshare.Demand, len(t.workspaces))
	var listed []string
	for key, bucket := range t.workspaces {
		if !strings.HasPrefix(key, terminalBucket) {
			t.demand[key] = relayshare.Demand{Offered: float64(bucket.offered.Swap(0)) / elapsed, Held: float64(bucket.held.Swap(0)) / elapsed}
			listed = append(listed, key)
		}
	}
	if len(listed) > maxDemands { // the busiest
		slices.SortFunc(listed, func(a, b string) int { return cmp.Compare(t.demand[b].Offered, t.demand[a].Offered) })
		for _, key := range listed[maxDemands:] {
			delete(t.demand, key)
		}
	}
	return t.demand
}

// Set replaces the throttled set with the server's latest list. A workspace that stays listed keeps its bucket (and
// its tokens) and takes the rate of its entry: the server divides the plan's rate among the edges that carry it.
func (t *Throttles) Set(entries []connectorprotocol.IngressThrottle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := make(map[string]*throttleBucket, len(entries))
	byHost := make(map[string]throttledRoute, len(entries))
	for _, e := range entries {
		// A workspace's browser terminals share one bucket of their own, apart from its allowance's.
		key := e.Workspace
		if e.Terminal {
			key = terminalBucket + key
		}
		limiter := next[key]
		if limiter == nil {
			if limiter = t.workspaces[key]; limiter == nil {
				limiter = &throttleBucket{Limiter: rate.NewLimiter(rate.Limit(e.BytesPerSecond), ingressPacingChunk)}
			} else if limiter.Limit() != rate.Limit(e.BytesPerSecond) {
				limiter.SetLimit(rate.Limit(e.BytesPerSecond))
			}
			next[key] = limiter
		}
		byHost[e.Hostname] = throttledRoute{bytes: limiter, resetsAt: e.ResetsAt}
	}
	t.workspaces = next
	t.byHost.Store(&byHost)
}

// pacer returns the bucket that paces hostname, or nil when its workspace runs at full speed.
func (t *Throttles) pacer(hostname string, now time.Time) (*throttleBucket, bool) {
	if t == nil {
		return nil, false
	}
	routes := t.byHost.Load()
	if routes == nil {
		return nil, false
	}
	route, ok := (*routes)[hostname]
	if !ok || (!route.resetsAt.IsZero() && !now.Before(route.resetsAt)) {
		return nil, false
	}
	return route.bytes, true
}

// Wait blocks until n bytes of hostname's traffic may pass; at once when its workspace is not throttled.
func (t *Throttles) Wait(ctx context.Context, hostname string, n int) error {
	limiter, ok := t.pacer(hostname, time.Now())
	if !ok {
		return nil
	}
	limiter.count(n, limiter.Tokens() < float64(min(n, limiter.Burst())))
	for n > 0 {
		chunk := min(n, limiter.Burst())
		if err := limiter.WaitN(ctx, chunk); err != nil {
			return err
		}
		n -= chunk
	}
	return nil
}

// Reserve takes n bytes of hostname's traffic from its workspace's bucket and returns how long the caller should wait before
// sending them (zero when the workspace is not throttled). The tokens are taken at once: a caller that sends early anyway leaves
// the workspace in debt, which later traffic repays.
func (t *Throttles) Reserve(hostname string, n int) time.Duration {
	now := time.Now()
	limiter, ok := t.pacer(hostname, now)
	if !ok {
		return 0
	}
	var delay time.Duration
	defer func(asked int) { limiter.count(asked, delay > 0) }(n)
	for n > 0 {
		chunk := min(n, limiter.Burst())
		delay = max(delay, limiter.ReserveN(now, chunk).DelayFrom(now))
		n -= chunk
	}
	return delay
}
