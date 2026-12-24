package native

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// silentAfter is how long a shared association may carry nothing at all from the machine, while a stream waits on it,
	// before another one is dialed beside it. A live machine acknowledges the stream's first packet within a round trip,
	// however slow its admission is, and sends a keepalive every 3 s. No shorter than mesh.SessionHeld: until then the dial could not reach another worker.
	silentAfter = mesh.SessionHeld
	// replacedCheck is how soon a waiting stream notices that another one replaced its silent association.
	replacedCheck = 250 * time.Millisecond
	// replaceDialBound is shorter than mesh heldContactWait (3 s): a dial that stays without any answer longer takes the
	// addresses of a machine's newer worker, away from an older one that is alive behind this computer's own network outage.
	replaceDialBound = 2500 * time.Millisecond
	// offlineWatch bounds the watch of a stream that has no admission answer to end it.
	offlineWatch = 30 * time.Second
)

var errReplaced = errors.New("the machine stopped answering on this connection and answers on a new one")

// received counts the packets the machine sent on this association.
func (s *Session) received() uint64 { return s.quic.Connection.ConnectionStats().PacketsReceived }

// untilSilent is ctx for the wait on the admission of connection. It also ends, with a ReconnectRequiredError as its cause,
// once the shared association carried nothing from the machine while a new one reached it.
func (s *Session) untilSilent(ctx context.Context, connection net.Conn) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	if stream, ok := connection.(*streamConn); ok && s.base != nil {
		go s.replaceWhenSilent(ctx, stream.received, func() { cancel(&ReconnectRequiredError{PeerID: s.peerID, Err: errReplaced}) })
	}
	return ctx, cancel
}

// replaceWhenSilent watches the association behind handle s for a stream asked for when it had received before packets. A
// machine whose worker was killed says nothing, and every open waited on that association until it ended by itself, 27 s
// later. While nothing arrives it dials the machine again; when that gets through, new callers get the new association and
// replaced is called. The old one keeps its streams and closes as usual. Every packet from the machine starts the wait again.
func (s *Session) replaceWhenSilent(ctx context.Context, before uint64, replaced func()) {
	defer safego.Report()
	heard := func() bool { return s.received() != before }
	since := time.Now()
	tick := time.NewTicker(replacedCheck)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.quic.Connection.Context().Done():
			return
		case <-tick.C:
		}
		if heard() {
			before, since = s.received(), time.Now()
			continue
		}
		if time.Since(since) < silentAfter && s.owner.hands(s.base) {
			continue
		}
		if s.owner.replaceShared(ctx, s.base, heard) {
			replaced()
			return
		}
		since = time.Now()
	}
}

// sharedKeyLocked is the key DialShared hands old out under, false once it no longer does. o.mu must be held.
func (o *Owner) sharedKeyLocked(old *Session) (sharedKey, bool) {
	for key, entry := range o.shared {
		if entry.base == old {
			return key, true
		}
	}
	return sharedKey{}, false
}

// replaceShared dials the peer of old, a silent shared association, and hands the new association out in its place. It
// reports whether old is no longer the one handed out. One such dial runs per peer; other callers wait for it. When it
// fails, or old is heard again meanwhile, old stays as it is.
func (o *Owner) replaceShared(ctx context.Context, old *Session, heard func() bool) bool {
	if !o.startWorker() {
		return false
	}
	defer o.workers.Done()
	o.mu.Lock()
	key, held := o.sharedKeyLocked(old)
	running := o.replacing[old.peerID]
	done := make(chan struct{})
	if held && running == nil {
		if o.replacing == nil {
			o.replacing = make(map[string]chan struct{})
		}
		o.replacing[old.peerID] = done
	}
	o.mu.Unlock()
	if !held {
		return true
	}
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
		}
		return !o.hands(old)
	}
	defer func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.replacing, old.peerID)
		close(done)
	}()

	// The dial is the owner's, not the open's that noticed: other opens wait for it too.
	dialCtx, cancel := context.WithTimeout(o.ctx, replaceDialBound)
	defer cancel()
	var next *Session
	descriptor, err := o.authority.Descriptor(old.peerID)
	if err == nil {
		next, err = o.Dial(dialCtx, descriptor, old.peerID, key.class)
	}
	if err != nil {
		diagnosticlog.TryInfo("native silent association", "replaced", false, "dial_failed", true)
		return !o.hands(old)
	}
	o.mu.Lock()
	entry := o.shared[key]
	replaced := entry != nil && entry.base == old && !heard()
	if replaced {
		entry.base = next
	}
	o.mu.Unlock()
	diagnosticlog.TryInfo("native silent association", "replaced", replaced, "dial_failed", false)
	if !replaced {
		_ = next.Close()
		return !o.hands(old)
	}
	if handle, ok := next.share(); ok {
		_ = handle.Close() // starts its linger, in case no caller comes
	}
	return true
}

// hands reports whether DialShared still hands old out.
func (o *Owner) hands(old *Session) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, held := o.sharedKeyLocked(old)
	return held
}
