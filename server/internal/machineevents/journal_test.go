package machineevents

import "testing"

// A journal says which names were notified, and that it may have missed some whenever the connection was not listening.
func TestJournalSaysWhenItMayHaveMissedSomething(t *testing.T) {
	h := NewHub(nil, nil)
	j := h.NewJournal("carrier:")
	take := func(complete bool, names int) {
		t.Helper()
		if got, ok := j.Take(); ok != complete || len(got) != names {
			t.Fatalf("took %v, complete %v; want %d names, %v", got, ok, names, complete)
		}
	}
	notify := func(key string) { h.eachCache(func(c invalidated) { c.drop(key) }) }
	take(false, 0)
	take(false, 0) // not listening
	h.resetCaches(true)
	take(false, 0) // before LISTEN took effect
	take(true, 0)
	notify("carrier:a")
	notify("carrier:a")
	notify("machine:b")
	take(true, 1)
	take(true, 0)
	notify("carrier:a")
	notify("carrier:")
	notify("carrier:b")
	take(false, 0)
	j.Lose()
	take(false, 0)
	h.resetCaches(false)
	take(false, 0)
	j.Close()
	if len(h.caches) != len(NewHub(nil, nil).caches) {
		t.Fatal("a closed journal is still notified")
	}
}
