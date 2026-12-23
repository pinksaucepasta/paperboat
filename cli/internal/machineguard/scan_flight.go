package machineguard

import (
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A scan of every socket is the only way macOS and Windows name a connection's owner, and any local user can ask for
// one by connecting. Scans may use one part in scanShare of a core, with scanCredit of that time saved up for a burst
// (0.2 s of scanning); past that they wait, never longer than scanCredit for one scan however long a loaded or paused
// computer made it. Nobody is refused or let in for it: a lookup waits for a real answer.
const (
	scanShare  = 10
	scanCredit = 2 * time.Second
)

// scanFlight shares one scan among all the lookups waiting for it. A lookup gets a scan that began after it asked, so a
// connection accepted before is in it.
type scanFlight[T any] struct {
	fetch func() (T, error)
	run   sync.Mutex // held by the scan at work

	mu   sync.Mutex
	next *scanCall[T] // the scan not begun yet
	paid time.Time    // the scans so far are paid for at this time (guarded by run)
}

type scanCall[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func (f *scanFlight[T]) get() (T, error) {
	f.mu.Lock()
	call := f.next
	if call == nil {
		call = &scanCall[T]{done: make(chan struct{})}
		f.next = call
		go f.scan(call)
	}
	f.mu.Unlock()
	<-call.done
	return call.value, call.err
}

func (f *scanFlight[T]) scan(call *scanCall[T]) {
	defer safego.Report()
	defer close(call.done)
	f.run.Lock()
	defer f.run.Unlock()
	//paperboat:allow-source-policy sleep owner=machineguard reason=bounded-socket-scan-share
	time.Sleep(time.Until(f.paid))
	f.mu.Lock()
	f.next = nil
	f.mu.Unlock()
	started := time.Now()
	call.value, call.err = f.fetch()
	if oldest := started.Add(-scanCredit); f.paid.Before(oldest) {
		f.paid = oldest
	}
	f.paid = f.paid.Add(min(scanShare*time.Since(started), scanCredit))
}
