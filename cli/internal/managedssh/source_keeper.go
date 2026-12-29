package managedssh

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// sourceLinger keeps an address after its last session: sshd still ends that connection, and the next one is at once.
	sourceLinger = time.Minute
	// sourceCheck is how often the held addresses are asked for again: a restarted machine guard has forgotten them.
	sourceCheck = 5 * time.Second
	// sourceTimeout bounds one request; the guard's own bound is about the same.
	sourceTimeout = 10 * time.Second
)

// SourceGuard is one connection to the machine guard. It keeps the last set of addresses on this computer until the
// connection closes.
type SourceGuard interface {
	SetSSHSources(ctx context.Context, sources []netip.Addr) error
	Close() error
}

// SourceKeeper has the bridge's source addresses (wire.LoopbackSource) on this computer only while sessions use them,
// for macOS, which routes no 127/8 address that is not configured.
type SourceKeeper struct {
	connect func(context.Context) (SourceGuard, error)

	mu       sync.Mutex // also held during a request, so the guard gets the sets in order
	guard    SourceGuard
	held     map[netip.Addr]*heldSource
	watching bool
}

type heldSource struct {
	sessions int
	idle     time.Time // when sessions became 0
}

func NewSourceKeeper(connect func(context.Context) (SourceGuard, error)) *SourceKeeper {
	return &SourceKeeper{connect: connect, held: map[netip.Addr]*heldSource{}}
}

// Available reports whether a machine guard that can add the addresses answers here.
func (k *SourceKeeper) Available(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	guard, err := k.connect(ctx)
	if err != nil {
		return false
	}
	_ = guard.Close()
	return true
}

// Hold has source on this computer until release, and sourceLinger longer.
func (k *SourceKeeper) Hold(ctx context.Context, source netip.Addr) (release func(), err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	hold, exists := k.held[source]
	if !exists {
		hold = &heldSource{}
		k.held[source] = hold
	}
	if !exists || !SourceBindable(source) {
		if err := k.send(ctx); err != nil {
			if !exists {
				delete(k.held, source)
			}
			return nil, err
		}
	}
	hold.sessions++
	if !k.watching {
		k.watching = true
		go k.watch()
	}
	return sync.OnceFunc(func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		hold.sessions--
		hold.idle = time.Now()
	}), nil
}

func (k *SourceKeeper) watch() {
	defer safego.Report()
	failing := false
	for {
		time.Sleep(sourceCheck)
		done, err := k.check(time.Now())
		if err != nil && !failing {
			diagnosticlog.TryWarn("managed SSH could not keep its source addresses on this computer; open sessions may stall until the machine guard answers", "error", err)
		}
		if failing = err != nil; done {
			return
		}
	}
}

// check forgets the addresses no session used for sourceLinger and asks for the others again; done: none is left.
func (k *SourceKeeper) check(now time.Time) (done bool, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for source, hold := range k.held {
		if hold.sessions == 0 && now.Sub(hold.idle) >= sourceLinger {
			delete(k.held, source)
		}
	}
	if len(k.held) == 0 {
		k.watching = false
		if k.guard != nil {
			_ = k.guard.Close() // the guard removes what this connection held
			k.guard = nil
		}
		return true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), sourceTimeout)
	defer cancel()
	return false, k.send(ctx)
}

// send gives the guard the whole held set; k.mu is held. A connection the guard ended (it restarted) fails once and then
// reports net.ErrClosed, so the third try is the first one on a new connection.
func (k *SourceKeeper) send(ctx context.Context) error {
	sources := make([]netip.Addr, 0, len(k.held))
	for source := range k.held {
		sources = append(sources, source)
	}
	var err error
	for range 3 {
		if k.guard == nil {
			if k.guard, err = k.connect(ctx); err != nil {
				k.guard = nil
				return err
			}
		}
		if err = k.guard.SetSSHSources(ctx, sources); err == nil {
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			k.guard = nil
		}
	}
	return err
}
