package forward

import (
	"sync"
	"testing"
	"time"
)

func TestForcedSeedDoesNotBlockOnSeedLock(t *testing.T) {
	holders := &stubHolders{block: make(chan struct{})}
	m := internalMesh(t, holders, nil)
	setPeers(t, m, testPeer("b", 1, ""))
	var once sync.Once
	release := func() { once.Do(func() { close(holders.block) }) }
	t.Cleanup(release)
	periodic := make(chan struct{})
	go func() { m.refreshSeed(m.ctx, false); close(periodic) }()
	waitFor(t, "periodic refresh in flight", func() bool { return holders.calls.Load() == 1 })

	forced := make(chan struct{})
	go func() { m.refreshSeed(m.ctx, true); close(forced) }()
	select {
	case <-forced:
	case <-time.After(time.Second):
		t.Fatal("a forced refresh waited on the refresh in flight")
	}
	if n := holders.calls.Load(); n != 1 {
		t.Fatalf("holder pages asked = %d, want the forced refresh skipped", n)
	}
	release()
	<-periodic
}

func TestForcedSeedPageCap(t *testing.T) {
	holders := &stubHolders{}
	m := internalMesh(t, holders, nil)
	setPeers(t, m, testPeer("b", 1, ""))
	m.refreshSeed(m.ctx, true)
	if n := holders.calls.Load(); n != maxForcedSeedPages {
		t.Fatalf("forced refresh read %d pages, want %d", n, maxForcedSeedPages)
	}
	m.seedMu.Lock()
	m.seededAt = time.Time{} // past the forced-refresh gap
	m.seedMu.Unlock()
	holders.calls.Store(0)
	m.refreshSeed(m.ctx, false)
	if n := holders.calls.Load(); n != maxSeedPages {
		t.Fatalf("periodic refresh read %d pages, want the full %d", n, maxSeedPages)
	}
}

// However many visitors of unknown names ask at once, the server is asked once for all of them, and a refresh already being read does not
// count for them: the name may be newer.
func TestRefreshIsSharedByItsCallers(t *testing.T) {
	holders := &stubHolders{block: make(chan struct{})}
	m := internalMesh(t, holders, nil)
	m.cfg.ByWorkspace = true
	setPeers(t, m, testPeer("b", 1, ""))
	reading := make(chan struct{})
	go func() { m.Refresh(m.ctx); close(reading) }()
	waitFor(t, "the first refresh to be reading", func() bool { return holders.calls.Load() == 1 })
	var callers sync.WaitGroup
	for range 50 {
		callers.Go(func() {
			if m.Refresh(m.ctx) {
				t.Error("a refresh that did not reach the end of the snapshot counts as up to date")
			}
		})
	}
	time.Sleep(200 * time.Millisecond) // all have asked
	close(holders.block)
	<-reading
	callers.Wait()
	if n := holders.calls.Load(); n != 2*maxSeedPages {
		t.Fatalf("%d pages read, want two refreshes of %d", n, maxSeedPages)
	}
}

// A peer names its own process, so it could hold a link for each name it makes up: only the newest few stay.
func TestLinksOfOneNodeAreBounded(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	p := testPeer("b", 1, "")
	setPeers(t, m, p)
	var links []*link
	for i := range maxNodeLinks + 2 {
		l, _ := testLink(t, m, p)
		l.instance, l.dialer, l.started = string(rune('a'+i)), "b", time.Now().Add(time.Duration(i)*time.Millisecond)
		if _, ok := m.install(l); !ok {
			t.Fatalf("link %d was not installed", i)
		}
		links = append(links, l)
	}
	for i, l := range links {
		if want := i < 2; l.sess.IsClosed() != want {
			t.Errorf("link %d closed=%v, want %v", i, l.sess.IsClosed(), want)
		}
	}
}

// A link that loses against the one we dialled still serves its visitors for a while: only the newest few of a node do.
func TestLosingLinksOfOneNodeAreBounded(t *testing.T) {
	m := internalMesh(t, &stubHolders{}, nil)
	p := testPeer("zz", 1, "") // above this node's id, so our own link wins
	setPeers(t, m, p)
	kept, _ := testLink(t, m, p)
	kept.dialer = m.cfg.NodeID
	if _, ok := m.install(kept); !ok {
		t.Fatal("link was not installed")
	}
	var losing []*link
	for i := range maxNodeLinks + 2 {
		l, _ := testLink(t, m, p)
		l.instance, l.dialer, l.started = kept.instance, p.NodeID, time.Now().Add(time.Duration(i)*time.Millisecond)
		l.active.Add(1)
		if won, ok := m.install(l); ok || won != kept {
			t.Fatalf("link %d replaced the one we dialled", i)
		}
		losing = append(losing, l)
	}
	for i, l := range losing {
		if want := i < 2; l.sess.IsClosed() != want {
			t.Errorf("losing link %d closed=%v, want %v", i, l.sess.IsClosed(), want)
		}
	}
	if kept.sess.IsClosed() {
		t.Error("the kept link was closed")
	}
}
