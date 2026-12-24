package native

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// silentAfter is how long a shared association may carry nothing at all from the machine after a stream was asked for
	// before another one is dialed beside it. A live machine acknowledges the stream's first packet within a round trip,
	// however slow its admission is, and sends a keepalive every 3 s besides.
	silentAfter = 3 * time.Second
	// replaceDialBound is shorter than mesh heldContactWait (3 s): the peer's WireGuard session is one for all its
	// associations, and an unanswered dial that lasts longer takes the addresses of a machine's newer worker, away from an
	// older one that is alive behind this computer's own network outage. Within it only a process that answers moves the
	// path, and the relay lets another one than the session's holder answer only when the holder does not (dupset.go).
	replaceDialBound = 2500 * time.Millisecond
	// offlineWatch bounds the watch of a stream that has no admission answer to end it.
	offlineWatch = 30 * time.Second
)

var errReplaced = errors.New("the machine stopped answering on this connection and answers on a new one")

// untilSilent is ctx for the wait on a stream's admission. It also ends, with a ReconnectRequiredError as its cause, once
// the shared association carried nothing from the machine while a new one reached it.
func (s *Session) untilSilent(ctx context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	if s.base != nil {
		go s.replaceWhenSilent(ctx, func() { cancel(&ReconnectRequiredError{PeerID: s.peerID, Err: errReplaced}) })
	}
	return ctx, cancel
}

// replaceWhenSilent watches the association behind handle s from the moment a stream was asked for. A machine whose worker
// was killed says nothing, and every open waited on that association until it ended by itself, 27 s later. While nothing
// arrives it dials the machine again; when that gets through, new callers get the new association and replaced is called.
// The old one keeps its streams and closes as usual. One packet from the machine ends the watch: nothing is dialed then.
func (s *Session) replaceWhenSilent(ctx context.Context, replaced func()) {
	defer safego.Report()
	heard := s.owner.heardFrom(s.peerID)
	tick := time.NewTicker(silentAfter)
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
			return
		}
		if s.owner.replaceShared(ctx, s.base, heard) {
			replaced()
			return
		}
	}
}

// heardFrom reports whether anything arrived from peerID since the call, on any association held with it then.
func (o *Owner) heardFrom(peerID string) func() bool {
	received := func(s *Session) uint64 { return s.quic.Connection.ConnectionStats().PacketsReceived }
	before := make(map[*Session]uint64)
	o.mu.Lock()
	for session := range o.sessions {
		if session.peerID == peerID {
			before[session] = received(session)
		}
	}
	o.mu.Unlock()
	return func() bool {
		for session, count := range before {
			if received(session) != count {
				return true
			}
		}
		return false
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
// reports whether old is replaced. One such dial runs per peer; other callers wait for it. When it fails, or old is heard
// again meanwhile, old stays as it is.
func (o *Owner) replaceShared(ctx context.Context, old *Session, heard func() bool) bool {
	if !o.startWorker() {
		return false
	}
	defer o.workers.Done()
	o.mu.Lock()
	key, held := o.sharedKeyLocked(old)
	running := o.replacing[old.peerID]
	if held && running == nil {
		if o.replacing == nil {
			o.replacing = make(map[string]chan struct{})
		}
		o.replacing[old.peerID] = make(chan struct{})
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
		o.mu.Lock()
		defer o.mu.Unlock()
		_, held = o.sharedKeyLocked(old)
		return !held
	}

	// The dial is the owner's, not the open's that noticed: other opens wait for it too.
	dialCtx, cancel := context.WithTimeout(o.ctx, replaceDialBound)
	defer cancel()
	var next *Session
	descriptor, err := o.authority.Descriptor(old.peerID)
	if err == nil {
		next, err = o.Dial(dialCtx, descriptor, old.peerID, key.class)
	}
	o.mu.Lock()
	entry := o.shared[key]
	replaced := err == nil && entry != nil && entry.base == old && !heard()
	if replaced {
		entry.base = next
	}
	close(o.replacing[old.peerID])
	delete(o.replacing, old.peerID)
	o.mu.Unlock()
	diagnosticlog.TryInfo("native silent association", "replaced", replaced, "dial_failed", err != nil)
	if err != nil {
		return false
	}
	if !replaced {
		_ = next.Close()
		return false
	}
	if handle, ok := next.share(); ok {
		_ = handle.Close() // starts its linger, in case no caller comes
	}
	return true
}
