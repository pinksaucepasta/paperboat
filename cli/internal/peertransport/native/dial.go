package native

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/quic-go/quic-go"
)

func retryablePeerDial(err error) bool {
	var failure *peerOperationFailure
	var idle *quic.IdleTimeoutError
	var transport *quic.TransportError
	var application *quic.ApplicationError
	// QUIC protocol/TLS and application rejections also unwrap to net.ErrClosed;
	// that sentinel alone must not turn a rejection into transport recovery.
	if errors.As(err, &transport) || errors.As(err, &application) {
		return false
	}
	return errors.As(err, &failure) && failure.retryable &&
		(errors.Is(err, net.ErrClosed) || errors.As(err, &idle))
}

// failedPeerDial keeps the client, its peer and their learned path for the next attempt (Dial retries at once): a
// failed attempt is usually a slow one, and rebuilding discovery and WireGuard for each retry never converged on a
// loaded machine (P-15). Only an unanswered handshake is restarted. Revocation, a changed contact and a detected peer
// restart (freshClientAfterPeerClose, mesh resetRestartedPeer) still tear down.
func (o *Owner) failedPeerDial(ctx context.Context, peerID string, client *tailnet.UDPClient, err error) error {
	failure := o.dialFailure(ctx, peerID, "peer_connect", "native_private_failed", err)
	if ctx.Err() == nil && retryablePeerDial(failure) {
		o.authority.RestartUnansweredHandshake(client)
	}
	return failure
}

// retryHandshake is the handshake timeout of a dial's retry-th attempt. The first attempt keeps its short wait (one
// second, or the restart wait), so a first flight lost with a restarted peer's session or a flow the listener missed is
// retried on a fresh flow at once. A retry on a path with the normal wait (0) waits longer, retryHandshakeLimit or the
// time left until the dial's deadline: it reuses the session and path (failedPeerDial), so mostly only the peer's
// answer is slow. A loaded Mac's host answered a first flight 1.35 s late and every 1 s attempt lost (P-15); meanwhile
// WireGuard repeats an unanswered initiation every RekeyTimeout (5 s) and magicsock sends over DERP while no direct path
// is trusted (~/ref/tailscale/wgengine/magicsock/endpoint.go:636 addrForSendLocked), so the wait lets the handshake
// complete on either path. NetBird gives an SSH dial one 30 s bound (~/ref/netbird/client/ssh/client/client.go:301).
// A restart wait (non-zero) stays short: that peer answers in milliseconds once it is up.
func retryHandshake(ctx context.Context, wait time.Duration, retry int) time.Duration {
	if wait != 0 || retry == 0 {
		return wait
	}
	limit := retryHandshakeLimit
	if deadline, bounded := ctx.Deadline(); bounded {
		limit = min(limit, max(time.Until(deadline), time.Millisecond))
	}
	return limit
}

// retryHandshakeLimit is wireguard-go's RekeyTimeout (5 s, device/constants.go) plus a second: a retry outlasts one
// repeated WireGuard initiation, and a retry flow the listener missed too is still followed by another one inside a
// 15-20 s dial bound instead of waiting out the deadline in silence (P-15 review).
const retryHandshakeLimit = 6 * time.Second

// Dial obtains a new QUIC association before any application request is sent.
// Recovering a lost handshake cannot replay exec, terminal input or transfer bytes.
func (o *Owner) Dial(ctx context.Context, descriptor mesh.Addr, peerID string, class peerquic.Class) (*Session, error) {
	// Non-admitted callers also need a finite setup budget. Admitted terminal
	// setup supplies its own credential deadline through the local API.
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	// The admission/caller context bounds setup; silent handshakes each expire
	// after one second. Do not return an intermediate 503 while recovery runs.
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	for retry := 0; ; retry++ {
		session, err := o.dialAttempt(dialCtx, descriptor, peerID, class, retry)
		if err == nil {
			return session, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if dialCtx.Err() != nil || !retryablePeerDial(err) {
			return nil, err
		}
		descriptor, err = o.authority.Descriptor(peerID)
		if err != nil {
			return nil, err
		}
	}
}

// sharedDial is one in-flight or finished association of DialShared.
type sharedDial struct {
	done chan struct{}
	base *Session
	err  error
}

type sharedKey struct {
	peerID string
	class  peerquic.Class
}

// DialShared is Dial with one QUIC association per peer and class: every caller gets a handle on the same association and
// opens its terminals and commands as streams on it, as Tailscale carries every connection to a peer over one tunnel. A
// dial per terminal pinned one of the client's 64 UDP flows each (tailnet.MaxFlows) and stopped a client at ~40 terminals
// (F21-164). The association closes when its last handle does, or with the peer; a closed one is dialed again.
func (o *Owner) DialShared(ctx context.Context, descriptor mesh.Addr, peerID string, class peerquic.Class) (*Session, error) {
	key := sharedKey{peerID, class}
	for {
		o.mu.Lock()
		if o.shared == nil {
			o.shared = make(map[sharedKey]*sharedDial)
		}
		entry := o.shared[key]
		if entry != nil && entry.base != nil {
			if handle, ok := entry.base.share(); ok {
				o.mu.Unlock()
				return handle, nil
			}
			delete(o.shared, key)
			entry = nil
		}
		if entry == nil {
			entry = &sharedDial{done: make(chan struct{})}
			o.shared[key] = entry
			o.mu.Unlock()
			base, err := o.Dial(ctx, descriptor, peerID, class)
			o.mu.Lock()
			entry.base, entry.err = base, err
			if err != nil {
				delete(o.shared, key)
			}
			close(entry.done)
			o.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if handle, ok := base.share(); ok {
				return handle, nil
			}
			_ = base.Close() // died before its first handle: release its flow and dial again
			continue
		}
		o.mu.Unlock()
		select {
		case <-entry.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		// A leader's own cancellation says nothing about the peer: retry. Any other failure is the peer's answer.
		if entry.err != nil && !errors.Is(entry.err, context.Canceled) && !errors.Is(entry.err, context.DeadlineExceeded) {
			return nil, entry.err
		}
	}
}

// OpenSessions is how many QUIC associations the owner holds (each pins one UDP flow).
func (o *Owner) OpenSessions() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.sessions)
}
