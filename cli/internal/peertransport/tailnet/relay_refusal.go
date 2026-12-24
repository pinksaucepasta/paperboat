package tailnet

import (
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/backoff"
)

// A relay refusing this machine's grant, a dial finding no current grant, or a probe arriving with no usable grant
// asks for a fresh grant on a jittered backoff per source (a relay's node id; "" for a recovery sweep every relay
// refused; regionalInboundRefusal for unanswerable probes), reset only by that source's own admission. Asking at once
// was ~22 renewals a minute from one relay refusing every ~5 s (pbvm4, 12-02); asking once per generation never asked
// again after a failed renewal (G-45). Per source, so a relay that admits does not reset the wait of one that keeps
// refusing. Tailscale's map poll retries on a 30 s capped backoff (control/controlclient/auto.go mapRoutine);
// renewals themselves still honour the server's Retry-After (refresh).
const (
	refusalRenewBase = 2 * time.Second
	refusalRenewCap  = time.Minute
	// regionalInboundRefusal is the source for peer probes this machine cannot answer for want of a grant.
	regionalInboundRefusal = "\x00inbound"
	// missingGrantSource prefixes a node id for dials that found no current grant for that relay.
	missingGrantSource = "\x00grant:"
	// outdatedGrantSource prefixes a node id for that relay's word that a peer's grant is newer than this machine's.
	outdatedGrantSource = "\x00outdated:"
	// outdatedQuiet without that word means the last one was settled: the next is another change. While a grant is
	// outdated the relay repeats it several times a second (derpquic tellOutdatedLocked).
	outdatedQuiet = 5 * time.Second
)

type refusalBackoff struct {
	mu      sync.Mutex
	sources map[string]refusalWait
	// outdated is when each relay last said that this machine's grant is outdated.
	outdated map[string]time.Time
}

type refusalWait struct {
	asks int
	next time.Time
}

// due reports whether a refusal from source at now may ask for a fresh grant, and if so starts its next wait.
func (b *refusalBackoff) due(source string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.sources[source]
	if now.Before(w.next) {
		return false
	}
	w.asks++
	w.next = now.Add(backoff.Retry(w.asks, refusalRenewBase, refusalRenewCap))
	if b.sources == nil {
		b.sources = make(map[string]refusalWait)
	}
	b.sources[source] = w
	for s, old := range b.sources { // a source quiet past twice the cap (a retired relay) starts over anyway: drop it
		if now.Sub(old.next) > 2*refusalRenewCap {
			delete(b.sources, s)
		}
	}
	return true
}

func (b *refusalBackoff) reset(source string) {
	b.mu.Lock()
	delete(b.sources, source)
	b.mu.Unlock()
}

// relayRefused asks for a fresh grant when source's backoff allows. A refusal is also a relay answer, so a renewal
// failing on its backoff retries now (still after any Retry-After).
func (a *Authority) relayRefused(source string) {
	if a.refusals.due(source, time.Now()) {
		a.RequestRefresh()
		a.relayAnswer()
	}
}

// relayAdmitted ends source's refusal backoff: that relay delivered a message under this machine's grant (or, for
// the recovery sweep, a relay prepared).
func (a *Authority) relayAdmitted(source string) { a.refusals.reset(source) }

// grantOutdated asks for a fresh grant because a peer's grant that a relay refused this machine with is newer: a change
// nobody announced to this machine, such as a team's saved policy. A renewal that does not settle it is asked for again on
// the refusal backoff only.
func (a *Authority) grantOutdated(nodeID string, now time.Time) {
	a.refusals.mu.Lock()
	settled := now.Sub(a.refusals.outdated[nodeID]) > outdatedQuiet
	if a.refusals.outdated == nil || len(a.refusals.outdated) > 2*MaxRegionalCandidates {
		a.refusals.outdated = make(map[string]time.Time) // bounded: relays long gone are forgotten
	}
	a.refusals.outdated[nodeID] = now
	a.refusals.mu.Unlock()
	source := outdatedGrantSource + nodeID
	if settled {
		a.refusals.reset(source)
	}
	if a.refusals.due(source, now) {
		a.RequestRefresh()
	}
}
