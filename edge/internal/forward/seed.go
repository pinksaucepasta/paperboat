package forward

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

const (
	// maxSeedPages bounds one seed refresh: 2048 pages of 500 names, far above any node's holdings.
	maxSeedPages = 2048
	// forceSeedGap is the shortest time between two forced refreshes, so unknown names cannot make the node hammer
	// the server.
	forceSeedGap = time.Second
	// maxForcedSeedPages bounds a request-time refresh: a visitor waits on it inside the forward's opening deadline
	// (2x dial+open timeout), and each page may cost up to 2*dial+open, so only a few pages fit. The periodic loop
	// still pages through everything.
	maxForcedSeedPages = 8
)

// seedLoop refreshes the holder map from the server (anti-entropy for what the watches miss) once the peer
// directory is known; a node with no peers never asks.
func (m *Mesh) seedLoop(ctx context.Context) {
	select {
	case <-m.peersReady:
	case <-ctx.Done():
		return
	}
	for {
		m.refreshSeed(ctx, false)
		if !sleep(ctx, backoff.Jitter(m.cfg.SeedInterval)) {
			return
		}
	}
}

// refreshSeed pages through the server's holder snapshot. A forced refresh (a forward found no holder that
// would take the visitor) never waits for a refresh already in flight, is skipped when one finished within
// forceSeedGap, and reads at most maxForcedSeedPages pages.
func (m *Mesh) refreshSeed(ctx context.Context, forced bool) {
	if m.peerSet().Len() == 0 {
		select {
		case <-m.peersReady: // the directory answered with no peers: nobody else can hold a name
			m.markSeeded()
		default:
		}
		return
	}
	pages := maxSeedPages
	if forced {
		if !m.seedMu.TryLock() {
			return
		}
		pages = maxForcedSeedPages
	} else {
		m.seedMu.Lock()
	}
	defer m.seedMu.Unlock()
	if forced && time.Since(m.seededAt) < forceSeedGap {
		return
	}
	complete, err := m.readSeed(ctx, pages)
	// A full refresh that read every page it may without an error is as loaded as the node gets; a forced one
	// counts only when it reached the end.
	if complete || !forced && err == nil {
		m.markSeeded()
	}
}

// readSeed reads up to pages pages of the snapshot into the holder map; complete when that was all of it. Caller holds m.seedMu.
func (m *Mesh) readSeed(ctx context.Context, pages int) (complete bool, err error) {
	page := ""
	var all []nodemesh.Holder
	for range pages {
		var resp nodemesh.HoldersResponse
		rctx, cancel := context.WithTimeout(ctx, 2*m.cfg.DialTimeout+m.cfg.OpenTimeout)
		resp, err = m.cfg.Holders.Holders(rctx, page, nodemesh.MaxHolderPage)
		cancel()
		if err != nil {
			break
		}
		valid := resp.Holders[:0:0]
		for _, h := range resp.Holders {
			if h.Validate() == nil {
				valid = append(valid, h)
			}
		}
		if all = append(all, valid...); !m.cfg.ByWorkspace {
			m.dir.ApplySeed(valid)
			all = nil
		}
		if resp.Next == "" {
			complete = true
			break
		}
		page = resp.Next
	}
	if complete && m.cfg.ByWorkspace {
		m.dir.ReplaceSeed(all)
	}
	m.seededAt = time.Now()
	m.report(StageLookup, "holder seed", err)
	return complete, err
}

// seedRefresh is one refresh that everyone who asked before it began reading waits for.
type seedRefresh struct {
	done chan struct{}
	ok   bool // set before done closes
}

// Refresh brings the holder map up to date with this moment on a node that only the server tells who holds what (Config.ByWorkspace),
// and reports whether it did: a name that is new has not been told yet. All callers of one moment share a refresh, and one begins at
// most every forceSeedGap, however many ask.
func (m *Mesh) Refresh(ctx context.Context) bool {
	if !m.cfg.ByWorkspace || m.peerSet().Len() == 0 {
		return false
	}
	m.mu.Lock()
	r := m.nextSeed
	if r == nil {
		life := m.ctx
		if life == nil || life.Err() != nil {
			m.mu.Unlock()
			return false
		}
		r = &seedRefresh{done: make(chan struct{})}
		m.nextSeed = r
		m.wg.Go(func() {
			defer close(r.done)
			m.seedMu.Lock()
			defer m.seedMu.Unlock()
			sleep(life, max(0, forceSeedGap-time.Since(m.seededAt)))
			m.mu.Lock()
			m.nextSeed = nil // whoever asks from now on needs the next one
			m.mu.Unlock()
			r.ok, _ = m.readSeed(life, maxSeedPages)
		})
	}
	m.mu.Unlock()
	select {
	case <-r.done:
		return r.ok
	case <-ctx.Done():
		return false
	}
}

// again reads the holders once more after none took a visitor.
func (m *Mesh) again(ctx context.Context) {
	if m.cfg.ByWorkspace {
		m.Refresh(ctx)
		return
	}
	m.refreshSeed(ctx, true)
}

// startupWait (measured from New) bounds how long a fresh node treats unheld names as "not loaded yet" rather than unknown, when the
// peer directory or holder snapshot keeps failing.
const startupWait = 30 * time.Second

func (m *Mesh) markSeeded() { m.seedOnce.Do(func() { close(m.seeded) }) }

// Starting reports whether the node has not yet loaded its peers and a full holder snapshot and is still within
// startupWait of its creation: a name no holder is known for may then be held elsewhere, so it is not unknown yet.
func (m *Mesh) Starting() bool {
	select {
	case <-m.seeded:
		return false
	default:
	}
	return m.cfg.Now().Sub(m.createdAt) < startupWait
}

// AwaitSeeded waits until the first load finished (true) or ctx ends (false).
func (m *Mesh) AwaitSeeded(ctx context.Context) bool {
	select {
	case <-m.seeded:
		return true
	case <-ctx.Done():
		return false
	}
}
