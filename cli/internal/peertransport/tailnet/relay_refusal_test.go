package tailnet

import (
	"testing"
	"time"
)

// A relay's word that a peer's grant is newer renews at once, also for the next change a few seconds later. While a
// renewal does not settle it, the relay repeats it several times a second and the backoff decides.
func TestAnOutdatedGrantIsRenewedAtOnceAndUnsettledOnesOnTheBackoff(t *testing.T) {
	a := &Authority{refreshNow: make(chan struct{}, 1)}
	now := time.Unix(1_800_000_000, 0)
	told := func(node string) (asked bool) {
		a.grantOutdated(node, now)
		select {
		case <-a.refreshNow:
			return true
		default:
			return false
		}
	}
	for change := range 5 {
		if !told("relay") {
			t.Fatalf("change %d did not renew the grant", change)
		}
		if told("relay") {
			t.Fatal("the same change renewed the grant twice at once")
		}
		now = now.Add(outdatedQuiet + time.Second)
	}
	if !told("relay") || !told("other relay") {
		t.Fatal("two relays share one wait")
	}
	asked := 0
	for range 4 * 60 {
		now = now.Add(250 * time.Millisecond)
		if told("relay") {
			asked++
		}
	}
	if asked < 2 || asked > 8 {
		t.Fatalf("a minute of the same unsettled word asked %d times", asked)
	}
}
