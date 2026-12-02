package tailnet

import (
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/backoff"
)

// A relay refusing this machine's grant (every relay in a recovery sweep, or one carrier's dial or read) asks for a
// fresh grant on one jittered backoff, reset only when a relay admits the machine. Asking at once on every refusal
// was ~22 renewals a minute from one relay refusing every ~5 s (pbvm4, 12-02); once per generation never asked
// again after a failed renewal (G-45). Tailscale's map poll retries on a 30 s capped backoff
// (control/controlclient/auto.go mapRoutine); renewals themselves still honour the server's Retry-After (refresh).
const (
	refusalRenewBase = 2 * time.Second
	refusalRenewCap  = time.Minute
)

type refusalBackoff struct {
	mu   sync.Mutex
	asks int
	next time.Time
}

// due reports whether a refusal at now may ask for a fresh grant, and if so starts the next wait.
func (b *refusalBackoff) due(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(b.next) {
		return false
	}
	b.asks++
	b.next = now.Add(backoff.Retry(b.asks, refusalRenewBase, refusalRenewCap))
	return true
}

func (b *refusalBackoff) reset() {
	b.mu.Lock()
	b.asks, b.next = 0, time.Time{}
	b.mu.Unlock()
}

// relayRefused asks for a fresh grant when the refusal backoff allows. A refusal is also a relay answer, so a renewal
// failing on its backoff retries now (still after any Retry-After).
func (a *Authority) relayRefused() {
	if a.refusals.due(time.Now()) {
		a.RequestRefresh()
		a.relayAnswer()
	}
}

// relayAdmitted ends the refusal backoff: a relay accepted this machine's grant.
func (a *Authority) relayAdmitted() { a.refusals.reset() }
