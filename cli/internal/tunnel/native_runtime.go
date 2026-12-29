package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	authpkg "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	hostauth "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/clientauthority"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/peertransport/endpointidentity"
)

type nativeRuntimeClock struct{}

func (nativeRuntimeClock) Now() time.Time { return serverclock.Now().UTC() }

type cliNativeNetworkAPI struct {
	issuer string
	auth   config.AuthSource
	http   *http.Client
	ask    *offlineCredentialAsk // the tunnel's shared Credential call; nil: a call of its own
}

// client is the account client for one peer-network request, bounded by the request's ctx. The saved token is used
// while still valid (StoredCredential); otherwise the shared Credential call is joined until ctx ends. A refresh that
// cannot reach Paperboat held the runtime build for its full 30 s, and the first offline open after a restart in an
// outage failed at its 10 s limit (P-23, review of the dial fix).
func (c cliNativeNetworkAPI) client(ctx context.Context) (*api.Client, error) {
	if stored, ok := c.auth.(storedCredentialSource); ok {
		credential, err := stored.StoredCredential()
		if err == nil {
			return api.New(c.issuer, credential, c.http), nil
		}
		var signedOut *authpkg.SignedOutError
		if errors.As(err, &signedOut) || errors.Is(err, context.Canceled) {
			return nil, err
		}
	}
	ask := c.ask
	if ask == nil {
		ask = &offlineCredentialAsk{}
	}
	call := ask.start(c.auth)
	select {
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return api.New(c.issuer, call.credential, c.http), nil
	case <-ctx.Done():
		return nil, contextOperationError(ctx)
	}
}

func (c cliNativeNetworkAPI) RegisterPeerNetwork(ctx context.Context, request api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error) {
	client, err := c.client(ctx)
	if err != nil {
		return api.PeerNetworkRegistrationResult{}, err
	}
	return client.RegisterPeerNetwork(ctx, request)
}

func (c cliNativeNetworkAPI) PeerNetworkConfiguration(ctx context.Context, request api.PeerNetworkConfigurationRequest) (api.PeerNetworkConfigurationResult, error) {
	client, err := c.client(ctx)
	if err != nil {
		return api.PeerNetworkConfigurationResult{}, err
	}
	return client.PeerNetworkConfiguration(ctx, request)
}

// cliNativeRuntime owns the one CLI-role authority and Tailcat engine shared
// by every admitted machine. Application sessions are still independently
// authorized and may be closed without replacing this runtime.
type cliNativeRuntime struct {
	accountID, endpointID string
	identityFingerprint   string
	authority             *tailnet.Authority
	owner                 *native.Owner
	identity              clientauthority.Authority
	cancel                context.CancelFunc
	done                  chan struct{}
	once                  sync.Once
	waking                sync.Map // machine IDs with a WakePeer connection in flight
	failedDials           sync.Map // machine ID -> time.Time of its last failed dial
	reachedDials          sync.Map // machine ID -> time.Time of its last successful dial
}

// NativeProbe is one measured round trip to an admitted machine, after its authenticated connection was set up.
type NativeProbe struct {
	Path string
	RTT  time.Duration
}

func (t *PeerTerminalTunnel) ProbeNative(ctx context.Context, machineID string, generation uint64) (NativeProbe, error) {
	if t == nil || ctx == nil || machineID == "" || generation == 0 {
		return NativeProbe{}, ErrPeerTerminalInvalid
	}
	credential, err := t.config.Auth.Credential()
	if err != nil {
		return NativeProbe{}, err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return NativeProbe{}, err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	authority, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	if err != nil {
		return NativeProbe{}, err
	}
	// A health probe opens no operation and so creates no grant: an engine that already admits
	// the machine needs no refresh first.
	admits := func(network *tailnet.Authority) bool { _, err := network.Descriptor(machineID); return err == nil }
	runtime, consumed, err := t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, authority, admits)
	if !consumed {
		authority.Clear()
	}
	if err != nil {
		return NativeProbe{}, err
	}
	session, err := runtime.Dial(ctx, machineID, peerquic.ClassInteractive)
	if err != nil {
		return NativeProbe{}, err
	}
	defer session.Close()
	// Dial returns a held connection without asking the peer: only the peer's answer is a sample.
	rtt, err := runtime.authority.Ping(ctx, machineID)
	if ctx.Err() != nil {
		return NativeProbe{}, contextOperationError(ctx)
	}
	if err != nil {
		return NativeProbe{}, err
	}
	path, err := runtime.authority.PeerPath(machineID)
	if err != nil {
		return NativeProbe{}, err
	}
	return NativeProbe{Path: path, RTT: rtt}, nil
}

type cliNativeStreamGroup struct {
	session     nativeApplicationSession
	target      *resolver.TerminalTarget
	application peerApplication
	consumer    string
	now         func() time.Time
	// resume opens terminal streams that move an attachment with its resume secret, not a credential.
	resume bool
}

type cliNativeTransferLease struct {
	runtime     *cliNativeRuntime
	dial        func(context.Context) (nativeApplicationSession, error)
	machineID   string
	target      *resolver.TerminalTarget
	application peerApplication
	now         func() time.Time
	mu          sync.Mutex
	session     nativeApplicationSession
	closed      bool
}

type nativePhaseFailure struct {
	stage string
	code  string
	err   error
}

func (e *nativePhaseFailure) Error() string {
	if e == nil {
		return "native peer operation failed"
	}
	switch e.stage {
	case "peer_authority":
		return "native peer authority could not be resolved"
	case "stream_open":
		return "native file transfer stream could not be opened"
	default:
		return "native peer operation failed"
	}
}
func (e *nativePhaseFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}
func (e *nativePhaseFailure) DiagnosticStage() string {
	if e == nil {
		return ""
	}
	return e.stage
}
func (e *nativePhaseFailure) DiagnosticCode() string {
	if e == nil {
		return ""
	}
	return e.code
}

func (l *cliNativeTransferLease) OpenTransferStream(ctx context.Context) (net.Conn, error) {
	if l == nil || ctx == nil {
		return nil, ErrPeerTerminalInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, net.ErrClosed
	}
	var lastOpenErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) || lastOpenErr == nil {
				return nil, contextOperationError(ctx)
			}
			return nil, lastOpenErr
		}
		if l.session == nil {
			var session nativeApplicationSession
			var err error
			if l.dial != nil {
				session, err = l.dial(ctx)
			} else if l.runtime != nil {
				session, err = l.runtime.Dial(ctx, l.machineID, peerquic.ClassTransfer)
			} else {
				err = ErrPeerTerminalInvalid
			}
			if err != nil {
				return nil, err
			}
			l.session = session
		}
		group := &cliNativeStreamGroup{session: l.session, target: l.target, application: l.application, consumer: "file_transfer", now: l.now}
		connection, err := group.OpenTransferStream(ctx)
		if err == nil {
			return connection, nil
		}
		lastOpenErr = err
		_ = l.session.Close()
		l.session = nil
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, contextOperationError(ctx)
			}
			return nil, lastOpenErr
		}
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.Canceled) || lastOpenErr == nil {
			return nil, contextOperationError(ctx)
		}
		return nil, lastOpenErr
	}
	if lastOpenErr != nil {
		return nil, lastOpenErr
	}
	return nil, net.ErrClosed
}

func (l *cliNativeTransferLease) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.session != nil {
		err := l.session.Close()
		l.session = nil
		return err
	}
	return nil
}

type nativeApplicationSession interface {
	OpenAuthorized(context.Context, streamauth.Header, string, string) (net.Conn, error)
	OpenOffline(context.Context, streamauth.Header) (net.Conn, error)
	Close() error
}

func (g *cliNativeStreamGroup) OpenStream(ctx context.Context) (nativeStream, error) {
	streamID := "stream_" + uuid.NewString()
	// A terminal attachment is the durable server-created session operation.
	// Other applications must retain their explicit operation binding.
	fallbackOperation := ""
	if g.consumer == "terminal" && g.target != nil {
		fallbackOperation = g.target.SessionID
	}
	var header streamauth.Header
	var err error
	if g.resume {
		// The deadline bounds only this stream's admission.
		header, err = streamauth.NewResume(g.target.SessionID, streamID, g.target.Auth.ResourceID, g.now().Add(time.Minute), 1<<40)
	} else {
		header, err = g.application.authorizationHeader(g.target, g.consumer, fallbackOperation, streamID, g.now().UTC())
	}
	if err != nil {
		return nil, err
	}
	if header.Offline {
		return g.session.OpenOffline(ctx, header)
	}
	streamEnd := diagnostics.ReconnectStep(ctx, "stream_authorize")
	stream, err := g.session.OpenAuthorized(ctx, header, g.target.Auth.ResourceID, peerconsumer.NetworkCapability(g.consumer))
	streamEnd(err)
	if err != nil && g.consumer == "file_transfer" {
		if ctx != nil && ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, contextOperationError(ctx)
			}
			err = errors.Join(err, contextOperationError(ctx))
		}
		if !errors.Is(err, context.Canceled) {
			return nil, &nativePhaseFailure{stage: "stream_open", code: "file_transfer_failed", err: err}
		}
	}
	return stream, err
}

func (g *cliNativeStreamGroup) Close() error { return g.session.Close() }

func (g *cliNativeStreamGroup) OpenTransferStream(ctx context.Context) (net.Conn, error) {
	stream, err := g.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	connection, ok := stream.(net.Conn)
	if !ok {
		_ = stream.Close()
		return nil, ErrPeerTerminalInvalid
	}
	return connection, nil
}

type cliNativeAuthorizedStream struct {
	net.Conn
	session nativeApplicationSession
	once    sync.Once
	err     error
}

// CloseWrite passes the half-close on: net.Conn does not promote it, and without it the SSH client's input EOF ended
// the whole stream (and was reported as a failure) instead of letting the remaining output arrive.
func (s *cliNativeAuthorizedStream) CloseWrite() error {
	if closer, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return ErrInputEOFUnsupported
}

func (s *cliNativeAuthorizedStream) Close() error {
	s.once.Do(func() { s.err = errors.Join(s.Conn.Close(), s.session.Close()) })
	return s.err
}

func (r *cliNativeRuntime) openApplication(ctx context.Context, machineID, consumer string, application peerApplication, target *resolver.TerminalTarget, now func() time.Time) (Conn, error) {
	if target == nil || target.Auth.ResourceID == "" && !target.Auth.Offline || peerconsumer.NetworkCapability(consumer) == "" {
		return nil, ErrPeerTerminalInvalid
	}
	session, err := r.Dial(ctx, machineID, peerquic.ClassInteractive)
	if err != nil {
		return nil, err
	}
	var sequence *atomic.Int64
	var sequenceSink func(int)
	if consumer == "terminal" {
		sequence = &atomic.Int64{}
		sequence.Store(int64(target.AfterSequence))
		sequenceSink = target.SequenceSink
		target.SequenceSink = func(value int) {
			sequence.Store(int64(value))
		}
	}
	group := &cliNativeStreamGroup{session: session, target: target, application: application, consumer: consumer, now: now, resume: target.Resume}
	if application.helper != nil {
		authEnd := diagnostics.ReconnectStep(ctx, "application_authenticate")
		var message helperMessageConnection
		var err error
		if consumer == "exec" {
			// One stream; its admission, preface, hello and start request go out in one flight (Session.OpenAuthorized).
			var unified *nativeMessageConnection
			var helloID string
			unified, helloID, err = startUnifiedNativeStream(ctx, group, target, "native")
			if err == nil {
				message = &pipelinedWelcome{helperMessageConnection: unified, helloID: helloID}
			}
		} else {
			message, err = authenticateUnifiedNativeStream(ctx, group, target, "native")
		}
		authEnd(err)
		if err != nil {
			_ = session.Close()
			return nil, err
		}
		connection, err := application.helper(ctx, message, target)
		if err != nil {
			_ = message.Close()
			return nil, err
		}
		if consumer == "terminal" {
			helper, ok := connection.(*helperTerminalConn)
			if !ok {
				connection.Close()
				return nil, ErrPeerTerminalInvalid
			}
			return newCursorTerminal(ctx, helper, sequence, sequenceSink), nil
		}
		return connection, nil
	}
	if application.raw != nil {
		stream, err := group.OpenStream(ctx)
		if err != nil {
			_ = session.Close()
			return nil, err
		}
		networkStream, ok := stream.(net.Conn)
		if !ok {
			_ = stream.Close()
			_ = session.Close()
			return nil, ErrPeerTerminalInvalid
		}
		connection, err := application.raw(ctx, &cliNativeAuthorizedStream{Conn: networkStream, session: session})
		if err != nil {
			_ = stream.Close()
			_ = session.Close()
		}
		return connection, err
	}
	_ = session.Close()
	return nil, ErrPeerTerminalInvalid
}

// PrepareNativeFileTransfer retains one authorized native association in the
// daemon and exposes only application-stream opening to the local CLI.
func (t *PeerTerminalTunnel) PrepareNativeFileTransfer(ctx context.Context, info resolver.ConnectInfo, operationID string) (DirectTransferStreamOpener, error) {
	if t == nil || ctx == nil || info.TargetKind != "machine" || info.MachineID == "" || info.MachineGeneration == 0 || info.Terminal == nil || info.Terminal.EnvironmentID == "" || info.Terminal.Auth.ResourceID == "" || operationID == "" {
		return nil, ErrPeerTerminalInvalid
	}
	credential, err := t.config.Auth.Credential()
	if err != nil {
		return nil, err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return nil, err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	// The transfer descriptor admits the exact remote machine. Native network
	// bindings authenticate that peer, including a teammate's account; loading
	// its private account-scoped certificate here would reject shared machines.
	authority, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{
		Store: t.config.Store, Client: client, Issuer: t.config.Issuer,
		AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID,
		Now: t.config.Now().UTC(),
	})
	if err != nil {
		return nil, err
	}
	runtime, consumed, err := t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, authority, hostRulesAdmission(info.Terminal, info.MachineID, peerconsumer.NetworkCapability(peerconsumer.FileTransfer)))
	if !consumed {
		authority.Clear()
	}
	if err != nil {
		return nil, err
	}
	return &cliNativeTransferLease{runtime: runtime, machineID: info.MachineID, target: info.Terminal, application: peerApplication{operationID: operationID}, now: t.config.Now}, nil
}

// acquireNativeRuntime returns the live runtime, refreshing its signed admission first, or starts
// one. A caller that creates no new peer grant passes admitted: a runtime that already admits its
// target is reused without that refresh round trip.
func (t *PeerTerminalTunnel) acquireNativeRuntime(ctx context.Context, accountID, endpointID string, identity clientauthority.Authority, admitted func(*tailnet.Authority) bool) (*cliNativeRuntime, bool, error) {
	if t == nil {
		return nil, false, ErrPeerTerminalInvalid
	}
	t.nativeMu.Lock()
	if t.nativeClosed {
		t.nativeMu.Unlock()
		return nil, false, net.ErrClosed
	}
	fingerprint := identity.LocalCertificate.Fingerprint()
	networkAPI := cliNativeNetworkAPI{issuer: t.config.Issuer, auth: t.config.Auth, http: t.config.HTTPClient, ask: &t.offlineAsk}
	if current := t.nativeRuntime; current != nil && current.alive() && current.accountID == accountID && current.endpointID == endpointID && current.identityFingerprint == fingerprint && identity.LocalCertificate.Claims.ExpiresAt.After(serverclock.Now().UTC()) {
		t.nativeMu.Unlock()
		if current.authority != nil {
			current.authority.CatchUp(ctx, networkAPI, t.config.HearsChanges == nil || t.config.HearsChanges())
		}
		diagnosticlog.TryInfo("native cache reuse", "stage", "admission_check", "predicate_present", admitted != nil)
		if admitted != nil && admitted(current.authority) {
			diagnosticlog.TryInfo("native cache reuse", "stage", "refresh_skipped")
			return current, false, nil
		}
		// The operation descriptor may have just created its peer grant. Refresh
		// signed admission before reusing the engine; the periodic refresh alone
		// cannot establish that this new operation is ready to open a stream.
		// Outside nativeMu (a server round trip held every other command behind it), and shared: a
		// renewal sent after this operation asked already carries its grant.
		diagnosticlog.TryInfo("native cache reuse", "stage", "refresh_required")
		refresh, cancel := context.WithTimeout(ctx, 10*time.Second)
		refreshEnd := diagnostics.ReconnectStep(ctx, "network_refresh")
		err := current.authority.RefreshForAdmission(refresh, networkAPI)
		refreshEnd(err)
		cancel()
		if err != nil {
			return nil, false, err
		}
		return current, false, nil
	}
	// Build the replacement outside nativeMu (G-13): closing the old runtime and registering the new one wait on the
	// network, and a dial parked on the mutex ignored its stream-open abort, so a stalled rebuild silently held every
	// SSH open behind it until OpenSSH's banner timer fired. One build runs at a time, on its own bounded context, so a
	// caller that gives up (its 10 s open bound, a pb redial) leaves the build to finish for the next attempt; every
	// caller waits for it only as long as its own context allows. Like Tailscale's engine reconfig, which runs off the
	// request path (~/ref/tailscale/ipn/ipnlocal/local.go authReconfig).
	build := t.nativeBuild
	leader := build == nil
	if leader {
		build = &nativeRuntimeBuild{done: make(chan struct{}), accountID: accountID, endpointID: endpointID, fingerprint: fingerprint}
		t.nativeBuild = build
		previous := t.nativeRuntime
		t.nativeRuntime = nil
		t.nativeBuilds.Add(1)
		go t.buildNativeRuntime(ctx, build, previous, networkAPI, accountID, endpointID, identity)
	}
	t.nativeMu.Unlock()
	diagnosticlog.TryInfo("native runtime rebuild", "stage", "wait", "initiator", strconv.FormatBool(leader))
	select {
	case <-build.done:
	case <-ctx.Done():
		// The leader's identity now belongs to the build, which clears it if the build fails.
		return nil, leader, context.Cause(ctx)
	}
	if build.err != nil {
		return nil, leader, build.err
	}
	if !leader && (build.accountID != accountID || build.endpointID != endpointID || build.fingerprint != fingerprint) {
		// Built for another identity: try again, which reuses or replaces it for this one.
		return t.acquireNativeRuntime(ctx, accountID, endpointID, identity, admitted)
	}
	return build.runtime, leader, nil
}

// nativeRuntimeBuildTimeout bounds one native runtime build (old close, registration, relay setup, engine start).
var nativeRuntimeBuildTimeout = 30 * time.Second

type nativeRuntimeBuild struct {
	done                               chan struct{}
	accountID, endpointID, fingerprint string
	runtime                            *cliNativeRuntime
	err                                error
}

func (t *PeerTerminalTunnel) buildNativeRuntime(request context.Context, build *nativeRuntimeBuild, previous *cliNativeRuntime, networkAPI cliNativeNetworkAPI, accountID, endpointID string, identity clientauthority.Authority) {
	defer t.nativeBuilds.Done()
	defer safego.Report()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(request), nativeRuntimeBuildTimeout)
	defer cancel()
	if t.lifetime != nil {
		stop := context.AfterFunc(t.lifetime, cancel)
		defer stop()
	}
	var runtime *cliNativeRuntime
	err := net.ErrClosed
	defer func() {
		t.nativeMu.Lock()
		closed := t.nativeClosed
		if err == nil && !closed {
			t.nativeRuntime = runtime
		}
		t.nativeBuild = nil
		t.nativeMu.Unlock()
		if err == nil && closed {
			_ = runtime.Close()
			runtime, err = nil, net.ErrClosed
		}
		if runtime == nil {
			identity.Clear()
		}
		build.runtime, build.err = runtime, err
		close(build.done)
	}()
	if previous != nil {
		_ = previous.Close()
	}
	started := time.Now()
	runtime, err = newCLINativeRuntime(ctx, t.config.Issuer, t.config.Store, networkAPI, t.config.HTTPClient, t.config.TLS, accountID, endpointID, identity, t.config.LocalMachineID, t.config.AuthorityHealth)
	diagnosticlog.TryInfo("native runtime rebuild", "stage", "built", "failed", strconv.FormatBool(err != nil), "duration_ms", strconv.FormatInt(time.Since(started).Milliseconds(), 10))
	if err != nil {
		runtime = nil
		return
	}
	runtime.identityFingerprint = build.fingerprint
}

// PathEligibility reports which kind of path carries traffic to machineID and a channel closed once it
// changes or ctx ends (tailnet.Authority.PathEligibility). An Unlimited file transfer sends only while it
// is direct or a self-hosted relay (PLAN 3b "File transfer modes"). Without a native runtime there is no
// path yet.
func (t *PeerTerminalTunnel) PathEligibility(ctx context.Context, machineID string) (tailnet.PathKind, <-chan struct{}) {
	if t != nil {
		t.nativeMu.Lock()
		runtime := t.nativeRuntime
		t.nativeMu.Unlock()
		if runtime != nil && runtime.authority != nil {
			return runtime.authority.PathEligibility(ctx, machineID)
		}
	}
	changed := make(chan struct{})
	go func() { <-ctx.Done(); close(changed) }()
	return tailnet.PathNone, changed
}

// WakePeer starts a connection to machineID in the background, one at a time per machine, so the engine looks
// for a path (nothing else produces traffic while an Unlimited transfer waits for one).
func (t *PeerTerminalTunnel) WakePeer(machineID string) {
	if t == nil {
		return
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime == nil || !runtime.alive() {
		return
	}
	if _, running := runtime.waking.LoadOrStore(machineID, struct{}{}); running {
		return
	}
	go func() {
		defer runtime.waking.Delete(machineID)
		// Dialing a live association sends nothing, so a machine whose UDP was blocked would keep its stale
		// endpoints: re-learn them first.
		if runtime.authority != nil {
			runtime.authority.ReSTUN("wake-peer")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if session, err := runtime.Dial(ctx, machineID, peerquic.ClassInteractive); err == nil {
			_ = session.Close()
		}
	}()
}

// RefreshNetwork renews the daemon's signed peer network now, for example when the server reports
// that a peer joined, left or changed its keys. Without a native runtime there is nothing to renew.
func (t *PeerTerminalTunnel) RefreshNetwork() {
	if t == nil {
		return
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime != nil && runtime.authority != nil {
		runtime.authority.ChangeAnnounced()
		runtime.authority.RequestRefresh()
	}
}

// LinkChanged passes a network change the app saw to the native runtime's engines (tailnet.Authority.LinkChanged);
// replaced says the network itself is another one. Without a native runtime nothing is bound to the old network.
func (t *PeerTerminalTunnel) LinkChanged(replaced bool) {
	if t == nil {
		return
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime != nil && runtime.authority != nil {
		runtime.authority.LinkChanged(replaced)
	}
}

// NativeRelayCandidates reads the same signed relay inventory used by native
// sessions. It initializes the daemon's shared native authority if needed.
func (t *PeerTerminalTunnel) NativeRelayCandidates(ctx context.Context) ([]tailnet.RegionalNode, error) {
	if t == nil || ctx == nil {
		return nil, ErrPeerTerminalInvalid
	}
	credential, err := t.config.Auth.Credential()
	if err != nil {
		return nil, err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return nil, err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	identity, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	if err != nil {
		return nil, err
	}
	runtime, consumed, err := t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, identity, nil)
	if !consumed {
		identity.Clear()
	}
	if err != nil {
		return nil, err
	}
	return runtime.authority.RegionalNodes(t.config.Now().UTC())
}

// ObserveRelayLatencies hands one round of this machine's own relay latency probes to the native runtime, which
// chooses the home relay from them. Without a runtime it does nothing.
func (t *PeerTerminalTunnel) ObserveRelayLatencies(at time.Time, probed []string, rtts map[string]time.Duration) {
	if t == nil {
		return
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime != nil && runtime.authority != nil {
		runtime.authority.SetRelayLatencies(at, probed, rtts)
	}
}

// NativeRelayProbeWake fires on the native runtime's network or link changes; nil without a runtime.
func (t *PeerTerminalTunnel) NativeRelayProbeWake() <-chan struct{} {
	if t == nil {
		return nil
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime == nil || runtime.authority == nil {
		return nil
	}
	return runtime.authority.RelayProbeWake()
}

// NativeRelaysInUse are the relays this machine is connected to: its home and the backup of it.
func (t *PeerTerminalTunnel) NativeRelaysInUse() []string {
	if t == nil {
		return nil
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime == nil || runtime.authority == nil {
		return nil
	}
	return []string{runtime.authority.HomeRelay().NodeID, runtime.authority.RegionalStatus().BackupNodeID}
}

// NativeRelayLatencies is the native runtime's latest round of relay latency probes and when it ran.
func (t *PeerTerminalTunnel) NativeRelayLatencies() (map[string]time.Duration, time.Time) {
	if t == nil {
		return nil, time.Time{}
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime == nil || runtime.authority == nil {
		return nil, time.Time{}
	}
	return runtime.authority.RelayLatencies()
}

func (r *cliNativeRuntime) alive() bool {
	if r == nil || r.done == nil {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// RegisterNetwork registers this daemon's peer identity with the server ahead of its first native
// operation, without starting the engine. Registering on first use made every existing machine learn a
// new peer at the moment of the user's first command, so that command waited for them (N2: the first
// ping from a just-paired machine lost its whole 10 s sample). Registration is idempotent: the engine's
// own registration later reuses the same key and publishes nothing new.
func (t *PeerTerminalTunnel) RegisterNetwork(ctx context.Context) error {
	if t == nil || ctx == nil {
		return ErrPeerTerminalInvalid
	}
	credential, err := t.config.Auth.Credential()
	if err != nil {
		return err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return err
	}
	// Close ends a running registration and waits for it, so it stores no key after a sign-out removed them.
	t.nativeMu.Lock()
	if t.nativeClosed {
		t.nativeMu.Unlock()
		return net.ErrClosed
	}
	t.warmWG.Add(1)
	t.nativeMu.Unlock()
	defer t.warmWG.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if t.lifetime != nil {
		defer context.AfterFunc(t.lifetime, cancel)()
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	identity, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	if err != nil {
		return err
	}
	defer identity.Clear()
	networkAPI := cliNativeNetworkAPI{issuer: t.config.Issuer, auth: t.config.Auth, http: t.config.HTTPClient, ask: &t.offlineAsk}
	authority, _, _, err := newCLINativeAuthority(ctx, t.config.Issuer, t.config.Store, networkAPI, t.config.HTTPClient, t.config.TLS, profile.Account.ID, profile.CLIClientSessionID, identity, t.config.LocalMachineID, t.config.AuthorityHealth)
	if err != nil {
		return err
	}
	return authority.Close()
}

func newCLINativeRuntime(ctx context.Context, issuer string, store config.ProfileStore, networkAPI tailnet.NetworkAPI, httpClient *http.Client, relayTrust *tls.Config, accountID, endpointID string, identity clientauthority.Authority, localMachineID string, onAuthority func(error)) (*cliNativeRuntime, error) {
	authority, peerTLS, relayTLS, err := newCLINativeAuthority(ctx, issuer, store, networkAPI, httpClient, relayTrust, accountID, endpointID, identity, localMachineID, onAuthority)
	if err != nil {
		return nil, err
	}
	if _, err = authority.ConfigureRegionalRelays(relayTLS); err != nil {
		_ = authority.Close()
		return nil, err
	}
	owner, err := native.NewOwner(native.Config{Authority: authority, TLS: peerTLS, Observe: observeCLINativePeerEvent, RefreshAuthority: func(ctx context.Context) error { return authority.RefreshForAdmission(ctx, networkAPI) }})
	if err != nil {
		_ = authority.Close()
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	runtime := &cliNativeRuntime{accountID: accountID, endpointID: endpointID, authority: authority, owner: owner, identity: identity, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer safego.Report()
		defer close(runtime.done)
		_ = authority.Run(runCtx, networkAPI)
	}()
	return runtime, nil
}

// issueCLILeaf stamps this endpoint's QUIC leaf on the server clock, the clock every peer judges it by
// (F21-02): a local clock 10 min ahead made leaves that start 9 min in the target's future.
func issueCLILeaf(identity clientauthority.Authority) (tls.Certificate, error) {
	now := serverclock.Now().UTC()
	lifetime := min(identity.LocalCertificate.Claims.ExpiresAt.Sub(now), 24*time.Hour)
	return endpointidentity.NewTLSCertificate(identity.LocalCertificate, identity.RootPublic, identity.LocalKeys.QUICPrivate, now, lifetime)
}

// newCLINativeAuthority builds the daemon's signed-network authority and registers its identity; it
// returns the peer and relay TLS configurations the engine needs.
func newCLINativeAuthority(ctx context.Context, issuer string, store config.ProfileStore, networkAPI tailnet.NetworkAPI, httpClient *http.Client, relayTrust *tls.Config, accountID, endpointID string, identity clientauthority.Authority, localMachineID string, onAuthority func(error)) (*tailnet.Authority, *tls.Config, *tls.Config, error) {
	if ctx == nil || issuer == "" || store.Path == "" || store.Secrets == nil || networkAPI == nil || httpClient == nil || relayTrust == nil || accountID == "" || endpointID == "" {
		return nil, nil, nil, ErrPeerTerminalInvalid
	}
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return nil, nil, nil, ErrPeerTerminalInvalid
	}
	fetcher, err := hostauth.NewHTTPJWKSFetcher(parsed.ResolveReference(&url.URL{Path: "/.well-known/jwks.json"}).String(), []string{parsed.Hostname()}, httpClient.Transport)
	if err != nil {
		return nil, nil, nil, err
	}
	keys, err := hostauth.NewJWKSCache(hostauth.JWKSConfig{Fetcher: fetcher, Clock: nativeRuntimeClock{}, TTL: 5 * time.Minute, RetainMissing: hostauth.DefaultRetainMissing})
	if err != nil {
		return nil, nil, nil, err
	}
	// No key set fetch here: a restart restores the last verified configuration (RegisterOrRestore), and the first
	// answer fetches the keys it names (knowSigningKeys).
	leaf, err := issueCLILeaf(identity)
	if err != nil {
		return nil, nil, nil, err
	}
	getCertificate := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		value, issueErr := issueCLILeaf(identity)
		return &value, issueErr
	}
	getClientCertificate := func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		value, issueErr := issueCLILeaf(identity)
		return &value, issueErr
	}
	peerTLS := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, InsecureSkipVerify: true, NextProtos: []string{peerquic.ALPN}, Certificates: []tls.Certificate{leaf}, GetCertificate: getCertificate, GetClientCertificate: getClientCertificate} //nolint:gosec
	relayTLS := relayTrust.Clone()
	relayTLS.MinVersion = tls.VersionTLS13
	relayTLS.Certificates = []tls.Certificate{leaf}
	relayTLS.GetClientCertificate = getClientCertificate
	self := tailnet.NetworkBinding{AccountID: accountID, EndpointID: endpointID, Role: peernetwork.RoleCLI, EndpointGeneration: identity.LocalCertificate.Claims.Generation, QUICCertificateFingerprint: identity.LocalCertificate.Fingerprint(), QUICPublicKey: base64.RawURLEncoding.EncodeToString(identity.LocalCertificate.Claims.QUICPublicKey)}
	authority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: store, Issuer: issuer, Self: self, Keys: keys, LocalMachineID: localMachineID, OnAuthority: onAuthority})
	if err != nil {
		return nil, nil, nil, err
	}
	// A configuration verified here and still within its signed lifetime is used at once and Run renews it in the
	// background; an expired one asks Paperboat first and is kept only when Paperboat cannot be reached
	// (RegisterOrRestore). A refusal drops the authority and its cache (rejectRefusedAuthority), and every host enforces
	// revocation from its own configuration.
	register, cancelRegister := context.WithTimeout(ctx, 15*time.Second)
	err = authority.RegisterOrRestore(register, networkAPI, false)
	cancelRegister()
	if err != nil {
		_ = authority.Close()
		return nil, nil, nil, err
	}
	return authority, peerTLS, relayTLS, nil
}

func observeCLINativePeerEvent(event native.Event) {
	if event.Kind == "connected" {
		// The path is a bounded enum, but a static success record is enough here;
		// peer identities and transport details stay out of process logs.
		diagnosticlog.TryInfo("native peer connected")
		return
	}
	if event.Err == nil {
		return
	}
	if errorreport.ProjectFault(context.Background(), "pb", "connect", "peer_connect", "native_private_failed", event.Err).Outcome == "canceled" {
		return
	}
	reporter := errorreport.Current()
	switch event.Kind {
	case "dial_failed":
		// Dial returns the same typed error to the foreground owner, which is
		// responsible for the single unexpected-failure capture.
		reporter.ObserveFailure(context.Background(), "pb", "connect", "peer_connect", "native_private_failed", event.Err)
	case "accept_failed":
		// Per-peer accept workers terminate here, so this callback owns their
		// final failure capture.
		reporter.CaptureFailure(context.Background(), "pb", "connect", "peer_connect", "native_private_failed", event.Err)
	case "serve_failed":
		// A worker-level serving failure is a lifecycle failure unless a
		// downstream boundary supplies its own more precise phase and code.
		reporter.CaptureFailure(context.Background(), "pb", "serve", "lifecycle", "service_failed", event.Err)
	}
}

func (r *cliNativeRuntime) Dial(ctx context.Context, machineID string, class peerquic.Class) (*native.Session, error) {
	if r == nil || r.owner == nil || machineID == "" {
		return nil, ErrPeerTerminalInvalid
	}
	lookupEnd := diagnostics.ReconnectStep(ctx, "peer_descriptor")
	descriptor, err := r.authority.Descriptor(machineID)
	lookupEnd(err)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, contextOperationError(ctx)
		}
		return nil, &nativePhaseFailure{stage: "peer_authority", code: "peer_authority_failed", err: err}
	}
	session, err := r.owner.DialShared(ctx, descriptor, machineID, class)
	switch {
	case err == nil:
		r.reachedDials.Store(machineID, time.Now())
	case !errors.Is(err, context.Canceled):
		r.failedDials.Store(machineID, time.Now())
	}
	return session, err
}

func (r *cliNativeRuntime) Close() error {
	if r == nil {
		return nil
	}
	var result error
	r.once.Do(func() {
		// A runtime whose start never finished has no cancel and nothing running: there is nothing to wait for.
		if r.cancel == nil {
			if r.owner != nil {
				result = r.owner.Close()
			}
			return
		}
		r.cancel()
		if r.owner != nil {
			result = r.owner.Close()
		}
		if r.done != nil {
			<-r.done
		}
		r.identity.Clear()
	})
	return errors.Join(result)
}

// NativeTransport is what the daemon's native runtime knows about its paths (F21-06): the path to each
// machine with an active native connection (direct or regional_relay, by machine ID) and the
// regional relay selection with the reason and probe failures of its last change. Zero when no native
// runtime runs.
type NativeTransport struct {
	Paths map[string]string
	Relay tailnet.RegionalStatus
	// NoPath lists the machines whose last dial failed within noPathWindow (and after their last success), with when it failed.
	NoPath map[string]time.Time
	// Reached and Failed are when each machine was last dialed successfully and unsuccessfully, kept for the process's life.
	Reached, Failed map[string]time.Time
	// Home is the relay this machine advertises as its home: its own lowest latency relay (tailnet.HomeRelay).
	Home tailnet.HomeRelay
	// NoRelay is the machines that have reported no relay connection (tailnet.Authority.PeersWithoutRelay).
	NoRelay map[string]bool
}

// PathTo is the carrier this runtime uses to reach machineID now, as pb status and the app name it: "direct",
// "relay" (a regional relay over UDP) or "wss" (a regional relay over its HTTPS 443 WebSocket);
// "" while no path to it is active. Everything inside stays the end-to-end peer TLS session.
func (n NativeTransport) PathTo(machineID string) string {
	switch n.Paths[machineID] {
	case "direct":
		return "direct"
	case "regional_relay":
		if n.Relay.LocalTransport == "derp_wss" {
			return "wss"
		}
		return "relay"
	}
	return ""
}

// noPathWindow is how long a failed dial keeps its machine reported as having no path: longer than the gap
// between a user's retries, short enough that an old failure is not reported once nobody is trying.
const noPathWindow = 2 * time.Minute

func (t *PeerTerminalTunnel) NativeTransport() NativeTransport {
	if t == nil {
		return NativeTransport{}
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeMu.Unlock()
	if runtime == nil || runtime.authority == nil {
		return NativeTransport{}
	}
	reached, failed, noPath := map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	runtime.reachedDials.Range(func(machineID, at any) bool { reached[machineID.(string)] = at.(time.Time); return true })
	runtime.failedDials.Range(func(machineID, at any) bool {
		id, failedAt := machineID.(string), at.(time.Time)
		failed[id] = failedAt
		if time.Since(failedAt) < noPathWindow && failedAt.After(reached[id]) {
			noPath[id] = failedAt
		}
		return true
	})
	return NativeTransport{Paths: runtime.authority.PeerPaths(), Relay: runtime.authority.RegionalStatus(), NoPath: noPath, Reached: reached, Failed: failed, Home: runtime.authority.HomeRelay(), NoRelay: runtime.authority.PeersWithoutRelay()}
}
