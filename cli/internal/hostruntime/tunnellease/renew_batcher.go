package tunnellease

import (
	"context"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A temporary tunnel renews its lease every TunnelLeaseDefaultRenewInterval; N temporary tunnels would be N requests
// per interval. The batcher collects the renewals that fall into one window and sends them as one
// request (F21-168: 1,000 temporary tunnels cost ~10 requests per interval, not 1,000).
const (
	renewBatchWindow  = time.Second
	renewBatchTimeout = 30 * time.Second
)

type renewSender func(context.Context, []api.TunnelLeaseRenewal, string) ([]api.TunnelLeaseRenewalResult, error)

type renewBatcher struct {
	send   renewSender
	window time.Duration

	mu      sync.Mutex
	pending []*pendingRenewal
	timer   *time.Timer
}

type pendingRenewal struct {
	item api.TunnelLeaseRenewal
	done chan api.TunnelLeaseRenewalResult // buffered: a flush never blocks on a caller that left
}

func newRenewBatcher(send renewSender) *renewBatcher {
	return &renewBatcher{send: send, window: renewBatchWindow}
}

// renew queues one lease and waits for its own result; ctx abandons the wait, not the request: the
// item keeps its idempotency key, so the caller's retry is safe.
func (b *renewBatcher) renew(ctx context.Context, item api.TunnelLeaseRenewal) (api.TunnelLease, error) {
	p := &pendingRenewal{item: item, done: make(chan api.TunnelLeaseRenewalResult, 1)}
	b.mu.Lock()
	b.pending = append(b.pending, p)
	if len(b.pending) >= api.MaxTunnelLeaseRenewals {
		b.flushLocked()
	} else if b.timer == nil {
		b.timer = time.AfterFunc(b.window, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.flushLocked()
		})
	}
	b.mu.Unlock()
	select {
	case result := <-p.done:
		return result.Lease, result.Err
	case <-ctx.Done():
		return api.TunnelLease{}, ctx.Err()
	}
}

// flushLocked sends the queued renewals, at most one per lease (the server refuses a batch that
// names a lease twice; a retry of an abandoned renewal waits for the next window).
func (b *renewBatcher) flushLocked() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	var batch, later []*pendingRenewal
	seen := map[string]bool{}
	for _, p := range b.pending {
		if seen[p.item.TunnelID] || len(batch) == api.MaxTunnelLeaseRenewals {
			later = append(later, p)
			continue
		}
		seen[p.item.TunnelID] = true
		batch = append(batch, p)
	}
	b.pending = later
	if len(later) > 0 {
		b.timer = time.AfterFunc(b.window, func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.flushLocked()
		})
	}
	if len(batch) > 0 {
		go b.run(batch)
	}
}

func (b *renewBatcher) run(batch []*pendingRenewal) {
	fail := func(err error) {
		for _, p := range batch {
			p.done <- api.TunnelLeaseRenewalResult{Err: err}
		}
	}
	key, err := newSessionIdempotencyKey(nil)
	if err != nil {
		fail(err)
		return
	}
	items := make([]api.TunnelLeaseRenewal, len(batch))
	for i, p := range batch {
		items[i] = p.item
	}
	ctx, cancel := context.WithTimeout(context.Background(), renewBatchTimeout)
	defer cancel()
	results, err := b.send(ctx, items, key)
	if err != nil {
		fail(err)
		return
	}
	for i, p := range batch {
		p.done <- results[i]
	}
}
