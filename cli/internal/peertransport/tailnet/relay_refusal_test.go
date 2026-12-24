package tailnet

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// A relay's word that a peer's grant is newer than this machine's renews it at once, for each of several team policies saved
// within seconds, and once for each: the relay repeats it until the renewed grant has reached it. While renewals bring the
// same rights again, they come on the backoff.
func TestAnOutdatedGrantIsRenewedAtOnceAndUnsettledOnesOnTheBackoff(t *testing.T) {
	a := &Authority{refreshNow: make(chan struct{}, 1)}
	now, generation := time.Unix(1_800_000_000, 0), uint64(0)
	renewed := func(policy uint64) {
		generation++
		a.relay.grants = map[string]peernetwork.RelayGrant{"relay": {Generation: generation, Memberships: []peernetwork.Scope{{ResourceGeneration: policy}, {ResourceGeneration: 1}}}}
	}
	told := func(generation uint64) (asked bool) {
		a.grantOutdated("relay", generation, now)
		select {
		case <-a.refreshNow:
			return true
		default:
			return false
		}
	}
	renewed(7)
	for policy := uint64(8); policy < 13; policy++ {
		if !told(generation) {
			t.Fatalf("the save of policy %d did not renew the grant at once", policy)
		}
		now = now.Add(250 * time.Millisecond)
		if told(generation) {
			t.Fatal("asked twice for one change")
		}
		renewed(policy)
		now = now.Add(250 * time.Millisecond)
		if told(generation - 1) {
			t.Fatal("asked again for a grant that is already renewed")
		}
		now = now.Add(1500 * time.Millisecond)
	}
	asked := 0
	for range 4 * 60 {
		now = now.Add(250 * time.Millisecond)
		if told(generation) {
			asked++
			renewed(12)
		}
	}
	if asked < 2 || asked > 8 {
		t.Fatalf("a minute of renewals that bring the same rights asked %d times", asked)
	}
}
