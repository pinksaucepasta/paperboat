package machineguard

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Lookups that arrive during a scan share the next one: it began after they asked, so it holds their connection.
func TestScanFlightSharesTheNextScan(t *testing.T) {
	var scans atomic.Int32
	began, release := make(chan struct{}, 2), make(chan struct{})
	flight := &scanFlight[int32]{fetch: func() (int32, error) {
		n := scans.Add(1)
		began <- struct{}{}
		<-release
		return n, nil
	}}
	var wg sync.WaitGroup
	lookup := func(want int32) {
		wg.Go(func() {
			if n, err := flight.get(); n != want || err != nil {
				t.Errorf("a lookup got scan %d, %v; want scan %d", n, err, want)
			}
		})
	}
	lookup(1)
	<-began
	for range 50 {
		lookup(2)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := scans.Load(); n != 2 {
		t.Fatalf("%d scans, want 2", n)
	}
}

// However many lookups another local user causes, scans take their share of a core and no more, and every lookup is
// still answered by a scan.
func TestScanFlightBoundsTheTimeSpentScanning(t *testing.T) {
	var spent atomic.Int64
	flight := &scanFlight[bool]{fetch: func() (bool, error) {
		started := time.Now()
		time.Sleep(5 * time.Millisecond)
		spent.Add(int64(time.Since(started)))
		return true, nil
	}}
	var wg sync.WaitGroup
	started := time.Now()
	for range 16 {
		wg.Go(func() {
			for time.Since(started) < time.Second {
				if answered, err := flight.get(); !answered || err != nil {
					t.Errorf("a lookup was not answered by a scan: %v", err)
				}
			}
		})
	}
	wg.Wait()
	allowed := scanCredit/scanShare + time.Since(started)/scanShare
	const last = 100 * time.Millisecond // the scan that crossed the line, on a loaded host
	if got := time.Duration(spent.Load()); got > allowed+last {
		t.Fatalf("%v of scanning in %v, want at most %v", got, time.Since(started), allowed)
	}
}

// A scan stretched by a loaded or paused computer does not hold every later lookup up for ten times as long.
func TestScanFlightCapsTheWaitAfterASlowScan(t *testing.T) {
	flight := &scanFlight[bool]{fetch: func() (bool, error) { return true, nil }}
	flight.fetch = func() (bool, error) {
		time.Sleep(2 * scanCredit / scanShare)
		return true, nil
	}
	for range 2 {
		_, _ = flight.get()
	}
	if wait := time.Until(flight.paid); wait > scanCredit {
		t.Fatalf("the next lookup waits %v, want at most %v", wait, scanCredit)
	}
}
