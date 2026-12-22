package connector

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// Datagrams is the datagram channel set of the stream's carrier; nil when packets must travel on the stream itself.
func (s *DataCarrierStream) Datagrams() *udpflow.Mux { return s.datagrams }

// PreferDatagrams asks the pool to replace this stream's TCP carrier by a QUIC one as soon as UDP gets through. A carrier
// dialled over TCP (an edge update, a passing loss of UDP) otherwise stays there, which only UDP tunnels notice.
func (s *DataCarrierStream) PreferDatagrams() {
	if s.preferDatagrams != nil {
		s.preferDatagrams()
	}
}

const (
	datagramRetryFirst = 30 * time.Second
	datagramRetryMost  = 10 * time.Minute
)

// preferDatagrams tries QUIC for carrier's slot until it works or the carrier is gone, one attempt at a time and ever
// more rarely. Then new streams use the QUIC carrier, and the TCP one closes once its open streams have ended.
func (p *DataCarrierPool) preferDatagrams(carrier *DataCarrier) {
	if p.config.Preferred != HTTP3 || !carrier.wantsDatagrams.CompareAndSwap(false, true) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == DataCarrierPoolClosed {
		return
	}
	p.workers.Add(1)
	go func() {
		defer safego.Report()
		defer p.workers.Done()
		for wait := p.datagramRetry; ; wait = min(2*wait, datagramRetryMost) {
			select {
			case <-p.ctx.Done():
				return
			case <-carrier.Done():
				return
			case <-time.After(wait):
			}
			if done := p.replaceByQUIC(carrier); done {
				break
			}
		}
		for carrier.ActiveStreams() > 0 {
			select {
			case <-p.ctx.Done():
				return
			case <-carrier.Done():
				return
			case <-time.After(time.Second):
			}
		}
		_ = carrier.closeFor(CloseReplacedByQUIC)
		p.removeClosed()
	}()
}

// replaceByQUIC reports whether carrier no longer needs replacing: a QUIC carrier took its slot, or something else did.
func (p *DataCarrierPool) replaceByQUIC(carrier *DataCarrier) bool {
	p.connectMu.Lock()
	defer p.connectMu.Unlock()
	slot, target := -1, DataCarrierTarget{}
	p.mu.RLock()
	for _, pooled := range p.carriers {
		if pooled.carrier == carrier && !pooled.draining && p.state == DataCarrierPoolReady {
			slot, target = pooled.slot, pooled.target
		}
	}
	p.mu.RUnlock()
	if slot < 0 || slot >= p.maximumCarriers || p.target(slot) != target {
		return true
	}
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Second)
	defer cancel()
	if err := p.connectSlot(ctx, slot, func(ctx context.Context, slot int) (DataCarrierDialResult, Transport, int, error) {
		request := p.dialRequest(HTTP3, slot, 1)
		result, err := p.dial(ctx, request)
		if err == nil {
			err = validateDataCarrierDialResult(request, result)
		}
		return result, HTTP3, 1, err
	}); err != nil {
		return false
	}
	p.fallbackUntil = time.Time{}
	p.mu.Lock()
	for _, pooled := range p.carriers {
		if pooled.carrier == carrier {
			pooled.draining = true
		}
	}
	p.mu.Unlock()
	return true
}
