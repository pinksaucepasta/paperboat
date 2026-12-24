// Package native owns Paperboat QUIC sessions over signed Tailcat authority.
// Application session ownership stays above the authorized carrier selection.
//
// Peer client cache rule: reuse the authority-owned client while its signed peer
// identity is unchanged; relay/bootstrap hints do not define identity. Authority
// revocation or identity replacement closes the affected client's flows immediately.
// A failed pre-application transport (closed socket or lost QUIC handshake) keeps
// the client, its peer and their path; only an unanswered WireGuard handshake is
// restarted. A detected peer restart retires the idle client (or resets its peer
// when flows still own it). Recheck current authority and retry the transport
// failure while the caller's deadline allows. Never retry
// authority, TLS, overload or caller cancellation; never replay application bytes.
package native

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net"
	"net/netip"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=native-regional-carrier
	"tailscale.com/tailcfg"
)

var ErrInvalid = errors.New("invalid native session")

const PrivateHTTP3ALPN = peerquic.PrivateHTTP3ALPN

type Event struct {
	Kind   string
	PeerID string
	Path   string
	Err    error
}

type peerOperationFailure struct {
	stage     string
	code      string
	err       error
	retryable bool
}

func (e *peerOperationFailure) Error() string {
	if e == nil {
		return "native peer operation failed"
	}
	switch e.stage {
	case "peer_authority":
		return "native peer authority check failed"
	case "peer_connect":
		return "native private peer connection failed"
	case "listener_accept":
		return "native peer listener could not accept a connection"
	default:
		return "native peer operation failed"
	}
}
func (e *peerOperationFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// NativeTransportRetryable distinguishes an operation-owned transport stop
// from cancellation of its caller. Only operational leaves can receive it.
func (e *peerOperationFailure) NativeTransportRetryable() bool { return e != nil && e.retryable }

func (e *peerOperationFailure) DiagnosticStage() string {
	if e == nil {
		return ""
	}
	return e.stage
}
func (e *peerOperationFailure) DiagnosticCode() string {
	if e == nil {
		return ""
	}
	return e.code
}

func classifyPeerOperationFailure(ctx context.Context, stage, code string, err error) error {
	if err == nil {
		return nil
	}
	retryable := ctx != nil && stage == "peer_connect" && peerFailureLeavesMatch(err, true)
	if ctx != nil && ctx.Err() != nil {
		cause := context.Cause(ctx)
		deadlineCause := false
		if cause != nil {
			causeType := reflect.TypeOf(cause)
			deadlineCause = causeType.Comparable() && cause == context.DeadlineExceeded
		}
		if errors.Is(ctx.Err(), context.Canceled) && !deadlineCause && peerFailureLeavesMatch(err, false) {
			if cause != nil {
				causeType := reflect.TypeOf(cause)
				if causeType.Comparable() && cause == ctx.Err() {
					return cause
				}
			}
			return errors.Join(ctx.Err(), cause)
		}
		// Keep the known phase on deadline failures while preserving the
		// caller's deadline cause alongside the transport error.
		err = errors.Join(err, ctx.Err(), cause)
	}
	return &peerOperationFailure{stage: stage, code: code, err: err, retryable: retryable}
}

func normalPeerServeTermination(err error) bool { return peerFailureLeavesMatch(err, false) }

func peerFailureLeavesMatch(err error, deadline bool) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	if err == nil {
		return true
	}
	const maximumErrorNodes = 16
	queue := []error{err}
	visited := 0
	for len(queue) != 0 {
		if visited >= maximumErrorNodes {
			return false
		}
		current := queue[0]
		queue = queue[1:]
		visited++
		if current == nil {
			return false
		}
		typeOf := reflect.TypeOf(current)
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() []error }:
			causes := wrapped.Unwrap()
			if len(causes) == 0 || len(causes) > maximumErrorNodes-visited-len(queue) {
				return false
			}
			added := false
			for _, cause := range causes {
				if cause != nil {
					queue = append(queue, cause)
					added = true
				}
			}
			if !added {
				return false
			}
		case interface{ Unwrap() error }:
			if cause := wrapped.Unwrap(); cause != nil {
				if visited+len(queue)+1 > maximumErrorNodes {
					return false
				}
				queue = append(queue, cause)
			} else if !normalPeerServeLeaf(current, typeOf, deadline) {
				return false
			}
		default:
			if !normalPeerServeLeaf(current, typeOf, deadline) {
				return false
			}
		}
	}
	return true
}

func normalPeerServeLeaf(err error, typeOf reflect.Type, deadline bool) bool {
	if !typeOf.Comparable() {
		return false
	}
	// The owner closing or abandoning a stream is how one ends (OrderlyStreamReset); only serving treats it as normal,
	// not the retry decision (deadline), which must not retry a stream the peer reset.
	return err == io.EOF || err == net.ErrClosed || err == context.Canceled || deadline && err == context.DeadlineExceeded || !deadline && OrderlyStreamReset(err)
}

type Config struct {
	Authority        *tailnet.Authority
	TLS              *tls.Config
	Observe          func(Event)
	RefreshAuthority func(context.Context) error
	// CatchUp, when set, runs before every incoming stream is admitted: it applies a change the held authority may
	// miss (tailnet.Authority.CatchUp), so a peer or this host revoked meanwhile is refused.
	CatchUp func(context.Context)
	// RequestRefresh asks the background renewal to run now (spaced and bounded by its owner); a peer refused for scope
	// is usually one the next signed network knows.
	RequestRefresh func()
	MeterIncoming  func(net.Conn, MeterBinding) net.Conn
	// DenyIncoming records a refused incoming stream in the host's flow log (Session.Deny).
	DenyIncoming func(DeniedStream)
	// AdmitOffline records and gates sessions started without Paperboat; nil refuses them all.
	AdmitOffline func(context.Context, OfflineAdmission) error
	// Maintenance, when set, is Paperboat's refusal while it is under maintenance: no session starts from the host's own
	// rules then. Open ones go on.
	Maintenance func(context.Context) error
	// Inbound, when set, admits every completed inbound handshake (InboundWatchdog.Admit).
	Inbound *InboundWatchdog
}

type Owner struct {
	authority        *tailnet.Authority
	tls              *tls.Config
	observe          func(Event)
	refreshAuthority func(context.Context) error
	catchUp          func(context.Context)
	requestRefresh   func()
	refreshRequested atomic.Int64 // unix nanoseconds of the last scope-refusal refresh request
	meterIncoming    func(net.Conn, MeterBinding) net.Conn
	denyIncoming     func(DeniedStream)
	admitOffline     func(context.Context, OfflineAdmission) error
	maintenance      func(context.Context) error
	inbound          *InboundWatchdog
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	closed           bool
	sessions         map[*Session]struct{}
	closingUntil     time.Time                 // latest end of a closed session's closing period; guarded by mu
	shared           map[sharedKey]*sharedDial // guarded by mu
	handshakes       map[string]*peerHandshake
	restart          restartTracker // clean closes of peers, the short handshake waits they open, measured handshakes; guarded by mu
	workers          sync.WaitGroup
	peerCloseSeen    func() (done func()) // tests only: watchPeerClose calls it before reading the cause, done after
}

func NewOwner(config Config) (*Owner, error) {
	if config.Authority == nil || config.TLS == nil || len(config.TLS.Certificates) == 0 {
		return nil, ErrInvalid
	}
	if err := config.Authority.UseStreamScopeFences(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Owner{authority: config.Authority, tls: config.TLS.Clone(), observe: config.Observe, refreshAuthority: config.RefreshAuthority, catchUp: config.CatchUp, requestRefresh: config.RequestRefresh, meterIncoming: config.MeterIncoming, denyIncoming: config.DenyIncoming, admitOffline: config.AdmitOffline, maintenance: config.Maintenance, inbound: config.Inbound, ctx: ctx, cancel: cancel, sessions: make(map[*Session]struct{})}, nil
}

func (o *Owner) emit(event Event) {
	if o.observe != nil {
		o.observe(event)
	}
}

// PathNotReadyError refuses a dial before any path to the peer exists: the signed configuration gives none of its direct
// endpoints yet and no relay became ready (just after pairing or a restart). Retrying a few seconds later works.
type PathNotReadyError struct{ cause error }

func (e *PathNotReadyError) Error() string {
	return "the machine is still starting: its direct endpoints are not known yet and no relay is ready; retry in a few seconds"
}
func (e *PathNotReadyError) Unwrap() error { return e.cause }

// pathReadyBudget bounds how long a dial waits for a relay when the peer has no direct endpoints: a relay handshake takes
// well under a second, a cold one from a slow host a few (the test host relay1d); past it nothing is coming.
const pathReadyBudget = 5 * time.Second

func (o *Owner) dialFailure(ctx context.Context, peerID, stage, code string, err error) error {
	failure := classifyPeerOperationFailure(ctx, stage, code, err)
	if ctx == nil || ctx.Err() == nil || !peerFailureLeavesMatch(failure, false) {
		o.emit(Event{Kind: "dial_failed", PeerID: peerID, Err: failure})
	}
	return failure
}

func (o *Owner) dialOnce(ctx context.Context, descriptor mesh.Addr, peerID string, class peerquic.Class, retry int) (*Session, error) {
	peerEnd := diagnostics.ReconnectStep(ctx, "peer_authority_lookup")
	peer, err := o.authority.Peer(peerID)
	peerEnd(err)
	if err != nil {
		return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", err)
	}
	clientEnd := diagnostics.ReconnectStep(ctx, "carrier_client")
	client, err := o.authority.Client(descriptor, peerID)
	clientEnd(err)
	if err != nil {
		return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", err)
	}
	client, err = o.freshClientAfterPeerClose(descriptor, peerID, client)
	if err != nil {
		return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", err)
	}
	// A peer whose own endpoints the signed configuration gives is reachable directly with no relay
	// (PLAN 3b "Direct paths without a relay"); only a peer without them needs a usable relay first.
	// A peer on this host with its endpoints never needs one: regional recovery bound to it probed a relay pair with
	// itself and reported "No relay is usable" while every other machine had relays (Linux test machine 2026-10-27).
	// A peer without its endpoints is reachable only through a relay, so with none ready within pathReadyBudget the dial
	// is refused with what is missing (PathNotReadyError) instead of waiting for its deadline (F20-02/04).
	hasEndpoints := o.authority.PeerHasEndpoints(peerID)
	if !hasEndpoints && !o.authority.HasRelay() {
		return nil, o.dialFailure(ctx, peerID, "peer_connect", "native_private_failed", &PathNotReadyError{})
	}
	if !o.authority.PeerIsLocal(peerID) || !hasEndpoints {
		prepareCtx := ctx
		if !hasEndpoints {
			var cancel context.CancelFunc
			prepareCtx, cancel = context.WithTimeout(ctx, pathReadyBudget)
			defer cancel()
		}
		regionalEnd := diagnostics.ReconnectStep(ctx, "regional_prepare")
		err := o.authority.PrepareRegional(prepareCtx, peerID)
		regionalEnd(err)
		if err != nil && ctx.Err() == nil && !hasEndpoints {
			return nil, o.dialFailure(ctx, peerID, "peer_connect", "native_private_failed", &PathNotReadyError{cause: err})
		}
		if err != nil && (ctx.Err() != nil || !hasEndpoints) {
			return nil, o.dialFailure(ctx, peerID, "peer_connect", "native_private_failed", err)
		}
	}
	carrierEnd := diagnostics.ReconnectStep(ctx, "carrier_dial")
	carrierStarted := time.Now()
	socket, err := client.Dial(ctx)
	carrierTook := time.Since(carrierStarted)
	carrierEnd(err)
	if err != nil {
		return nil, o.failedPeerDial(ctx, peerID, client, err)
	}
	tlsConfig := boundTLS(o.tls, peer, false)
	if class == peerquic.ClassPreview {
		tlsConfig.NextProtos = []string{PrivateHTTP3ALPN}
	}
	pathBefore, _ := o.authority.PeerPath(peerID)
	started := time.Now()
	diagnosticlog.TryInfo("native handshake path", "stage", "start", "path_category", pathBefore)
	handshakeEnd := diagnostics.ReconnectStep(ctx, "quic_handshake")
	sessionConfig := peerquic.DevelopmentSessionConfig(class)
	wait := o.handshakeWait(peerID, carrierTook)
	sessionConfig.HandshakeTimeout = retryHandshake(ctx, wait, retry)
	quicSession, err := peerquic.DialPacket(ctx, socket, tlsConfig, sessionConfig)
	handshakeEnd(err)
	pathAfter, _ := o.authority.PeerPath(peerID)
	diagnosticlog.TryInfo("native handshake path", "stage", "end", "path_category", pathAfter, "failed", err != nil)
	o.mu.Lock()
	if err == nil {
		o.restart.succeeded(peerID, time.Since(started), time.Now())
	} else {
		o.restart.failed(peerID, wait, time.Now())
	}
	o.mu.Unlock()
	if err != nil {
		// DialPacket releases its failed socket before the shared cache decision.
		return nil, o.failedPeerDial(ctx, peerID, client, err)
	}
	if current, currentErr := o.authority.Peer(peerID); currentErr != nil || current != peer {
		_ = quicSession.Close()
		if currentErr != nil {
			return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", errors.Join(tailnet.ErrAdmission, currentErr))
		}
		return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", tailnet.ErrAdmission)
	}
	session, err := newSession(o, peerID, peer, quicSession)
	if err != nil {
		_ = quicSession.Close()
		return nil, o.dialFailure(ctx, peerID, "peer_authority", "peer_authority_failed", err)
	}
	// A dialed session reads offers from its first moment: a generation that
	// serves every application moves sessions without a terminal too.
	session.routerMu.Lock()
	routerErr := session.ensureRouterLocked()
	session.routerMu.Unlock()
	if routerErr != nil {
		_ = session.Close()
		return nil, routerErr
	}
	go o.watchPeerClose(session)
	if err := o.add(session); err != nil {
		_ = session.Close()
		return nil, err
	}
	go o.watchConfirmation(session) // the caller does not wait: no round trip is added
	if !o.authority.PeerIsLocal(peerID) {
		o.authority.BindRegionalPeer(peerID) // relay status describes the pair last in use
	}
	path, _ := o.authority.PeerPath(peerID)
	o.emit(Event{Kind: "connected", PeerID: peerID, Path: path})
	return session, nil
}

func (o *Owner) Listen(ctx context.Context, region *tailcfg.DERPRegion, serve func(context.Context, *Session) error) error {
	if ctx == nil || serve == nil {
		return ErrInvalid
	}
	server, err := o.authority.Listen(region)
	if err != nil {
		return classifyPeerOperationFailure(ctx, "listener_bind", "native_private_failed", err)
	}
	if err := o.authority.PrepareRegional(ctx, ""); err != nil {
		return classifyPeerOperationFailure(ctx, "peer_connect", "native_private_failed", err)
	}
	for {
		socket, acceptErr := server.Accept(ctx)
		if acceptErr != nil {
			return classifyPeerOperationFailure(ctx, "listener_accept", "native_private_failed", acceptErr)
		}
		remote, parseErr := netip.ParseAddrPort(socket.RemoteAddr().String())
		peer, peerErr := o.authority.PeerAt(remote.Addr())
		if parseErr != nil || peerErr != nil {
			_ = socket.Close()
			continue
		}
		if !o.startWorker() {
			// Close already waited for workers: a worker started now would outlive it.
			_ = socket.Close()
			return classifyPeerOperationFailure(ctx, "listener_accept", "native_private_failed", net.ErrClosed)
		}
		go func() {
			defer o.workers.Done()
			listenerConfig := peerquic.DevelopmentSessionConfig(peerquic.ClassInteractive)
			listenerConfig.AcceptsHTTP3, listenerConfig.AcceptsDatagrams = true, true
			listener, listenErr := peerquic.ListenPacket(socket, boundTLS(o.tls, peer, true), listenerConfig)
			if listenErr != nil {
				failure := classifyPeerOperationFailure(ctx, "peer_connect", "native_private_failed", listenErr)
				if ctx.Err() == nil || !normalPeerServeTermination(failure) {
					o.emit(Event{Kind: "accept_failed", PeerID: peer.EndpointID, Err: failure})
				}
				return
			}
			defer listener.Close()
			handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
			quicSession, sessionErr := listener.Accept(handshake)
			if sessionErr != nil {
				failure := classifyPeerOperationFailure(handshake, "peer_connect", "native_private_failed", sessionErr)
				if ctx.Err() == nil || !normalPeerServeTermination(failure) {
					o.emit(Event{Kind: "accept_failed", PeerID: peer.EndpointID, Err: failure})
				}
				cancel()
				return
			}
			cancel()
			if current, currentErr := o.authority.Peer(peer.EndpointID); currentErr != nil || current != peer {
				_ = quicSession.Close()
				if currentErr != nil {
					failure := classifyPeerOperationFailure(ctx, "peer_authority", "peer_authority_failed", currentErr)
					if ctx.Err() == nil || !normalPeerServeTermination(failure) {
						o.emit(Event{Kind: "accept_failed", PeerID: peer.EndpointID, Err: failure})
					}
				}
				return
			}
			if o.inbound != nil && !o.inbound.Admit() {
				_ = quicSession.Close() // this listener is being rebuilt; the peer redials the new one
				return
			}
			session, err := newSession(o, peer.EndpointID, peer, quicSession)
			if err != nil {
				_ = quicSession.Close()
				o.emit(Event{Kind: "accept_failed", PeerID: peer.EndpointID, Err: err})
				return
			}
			if o.add(session) != nil {
				_ = session.Close()
				return
			}
			if !o.authority.PeerIsLocal(peer.EndpointID) {
				o.authority.BindRegionalPeer(peer.EndpointID)
			}
			defer session.Close()
			o.emit(Event{Kind: "accepted", PeerID: peer.EndpointID})
			if serveErr := serve(o.ctx, session); !normalPeerServeTermination(serveErr) {
				o.emit(Event{Kind: "serve_failed", PeerID: peer.EndpointID, Err: serveErr})
			}
		}()
	}
}

func boundTLS(base *tls.Config, peer tailnet.NetworkBinding, server bool) *tls.Config {
	result := base.Clone()
	previous := result.VerifyConnection
	result.VerifyConnection = func(state tls.ConnectionState) error {
		if previous != nil {
			if err := previous(state); err != nil {
				return err
			}
		}
		if len(state.PeerCertificates) != 1 {
			return ErrInvalid
		}
		leaf := state.PeerCertificates[0]
		// Both peers stamp and judge leaves on the server clock (F21-02), like Tailscale judges key expiry on control's
		// time (~/ref/tailscale/ipn/ipnlocal/expiry.go); the leaf's NotBefore is backdated a minute (endpointidentity) for
		// the skew below serverclock.Threshold that is not corrected.
		now := serverclock.Now()
		if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
			diagnosticlog.TryWarn("native peer certificate refused", "reason", "outside_validity", "peer", peer.EndpointID,
				"not_before", leaf.NotBefore.UTC(), "not_after", leaf.NotAfter.UTC(), "server_clock_offset", serverclock.Offset().String())
			return fmt.Errorf("%w: peer certificate is valid %s to %s, outside the server-clock time %s", ErrInvalid,
				leaf.NotBefore.UTC().Format(time.RFC3339), leaf.NotAfter.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		}
		if leaf.NotAfter.Sub(leaf.NotBefore) > 24*time.Hour+time.Minute {
			return ErrInvalid
		}
		want, err := base64url.Decode(peer.QUICPublicKey)
		public, ok := leaf.PublicKey.(ed25519.PublicKey)
		if err != nil || len(want) != ed25519.PublicKeySize || !ok || !bytes.Equal(public, want) {
			return ErrInvalid
		}
		if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
			return ErrInvalid
		}
		return nil
	}
	if server {
		result.ClientAuth = tls.RequireAnyClientCert
		result.NextProtos = []string{peerquic.ALPN, PrivateHTTP3ALPN}
	}
	return result
}

func (o *Owner) add(session *Session) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return net.ErrClosed
	}
	o.sessions[session] = struct{}{}
	return nil
}

// startWorker counts a worker unless Close has begun; Close sets closed under
// the same lock before it waits, so every counted worker is awaited.
func (o *Owner) startWorker() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	o.workers.Add(1)
	return true
}
func (o *Owner) remove(session *Session) {
	until := time.Now().Add(session.quic.ClosingPeriod())
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.sessions, session)
	if until.After(o.closingUntil) {
		o.closingUntil = until
	}
}

func (o *Owner) Close() error {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	o.closed = true
	diagnosticlog.TryInfo("native owner close", "stage", "cancel_start", "sessions", len(o.sessions))
	o.cancel()
	sessions := make([]*Session, 0, len(o.sessions))
	for session := range o.sessions {
		sessions = append(sessions, session)
	}
	o.mu.Unlock()
	diagnosticlog.TryInfo("native owner close", "stage", "sessions_snapshot", "sessions", len(sessions))
	// Every QUIC association has a bounded close-frame flush. Initiate all
	// independent closes before joining, so shutdown pays one flush window,
	// rather than one window per peer.
	failures := make([]error, len(sessions))
	var closing sync.WaitGroup
	for i, session := range sessions {
		closing.Add(1)
		go func() { defer closing.Done(); failures[i] = session.Close() }()
	}
	closing.Wait()
	result := errors.Join(failures...)
	// A CONNECTION_CLOSE is only queued in the userspace path: closing the network now drops it, and the peer's
	// streams hang until its idle timeout.
	o.mu.Lock()
	closingUntil := o.closingUntil
	o.mu.Unlock()
	//paperboat:allow-source-policy sleep owner=peertransport-native reason=bounded-close-packet-flush
	time.Sleep(time.Until(closingUntil))
	result = errors.Join(result, o.authority.Close())
	o.workers.Wait()
	return result
}
