package lanscan

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestPortOrderIsEveryPortOnceWebAndKnownFirst(t *testing.T) {
	known, others := PortOrder()
	all := slices.Concat(known, others)
	if len(all) != 65535 || known[0] != 22 || known[1] != 80 || slices.IsSorted(others) {
		t.Fatalf("%d ports, known %v", len(all), known)
	}
	slices.Sort(all)
	if len(slices.Compact(all)) != 65535 || all[0] != 1 {
		t.Fatal("a port is missing or twice")
	}
}

// fakeDevice answers after a millisecond. refuses: a closed port says so, else it says nothing. limit: it says nothing
// at all to connects past that many in 100 ms.
type fakeDevice struct {
	open    []int
	refuses bool
	limit   int

	mu     sync.Mutex
	recent []time.Time
}

func (d *fakeDevice) dial(ctx context.Context, _, address string) (net.Conn, error) {
	port := int(netip.MustParseAddrPort(address).Port())
	d.mu.Lock()
	now := time.Now()
	for len(d.recent) > 0 && now.Sub(d.recent[0]) > 100*time.Millisecond {
		d.recent = d.recent[1:]
	}
	d.recent = append(d.recent, now)
	dropped := d.limit > 0 && len(d.recent) > d.limit
	d.mu.Unlock()
	open := slices.Contains(d.open, port)
	if dropped || !open && !d.refuses {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	time.Sleep(time.Millisecond)
	if !open {
		return nil, &net.OpError{Op: "dial", Err: refusedErrno}
	}
	client, peer := net.Pipe()
	_ = peer.Close()
	return client, nil
}

// Every open port of a quick device, of one that says nothing to closed ports and of one that drops connects when
// hurried. The times are of the fake device's clock.
func TestSweepFindsEveryOpenPort(t *testing.T) {
	open := []int{22, 80, 1, 4999, 40000, 65535}
	for name, c := range map[string]struct {
		device *fakeDevice
		within time.Duration
	}{
		"quick":    {&fakeDevice{open: open, refuses: true}, 5 * time.Second},
		"silent":   {&fakeDevice{open: open}, 90 * time.Second},
		"dropping": {&fakeDevice{open: open, refuses: true, limit: 120}, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				known, others := PortOrder()
				tempo := &Tempo{Max: 512}
				start := time.Now()
				var got []int
				for chunk := range slices.Chunk(others, 1024) {
					if got == nil {
						got = SweepPorts(t.Context(), c.device.dial, netip.MustParseAddr("192.168.1.20"), known, tempo)
					}
					got = append(got, SweepPorts(t.Context(), c.device.dial, netip.MustParseAddr("192.168.1.20"), chunk, tempo)...)
				}
				took := time.Since(start)
				slices.Sort(got)
				want := slices.Sorted(slices.Values(open))
				t.Logf("every port in %s, at most %d a second", took, tempo.PerSecond)
				if !slices.Equal(got, want) || took > c.within {
					t.Fatalf("open %v in %s", got, took)
				}
			})
		})
	}
}

func TestTempoWaitsAsLongAsTheDeviceNeeds(t *testing.T) {
	tempo := &Tempo{Max: 512, InFlight: 512}
	if got := tempo.timeout(false); got != time.Second {
		t.Fatalf("before an answer %s", got)
	}
	tempo.answered(2 * time.Millisecond)
	if first, again := tempo.timeout(false), tempo.timeout(true); first != 100*time.Millisecond || again != 300*time.Millisecond {
		t.Fatalf("a quick device %s, then %s", first, again)
	}
	queue := func() {
		for !tempo.due() {
			tempo.answered(200 * time.Millisecond)
		}
		tempo.decide(false)
	}
	queue()
	if tempo.InFlight != 64 {
		t.Fatalf("late answers: %d at once", tempo.InFlight)
	}
	queue()
	if tempo.InFlight != 512 || !tempo.Patient {
		t.Fatalf("holding back did not help: %d at once", tempo.InFlight)
	}
}
