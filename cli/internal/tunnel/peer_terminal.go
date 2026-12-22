package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	authpkg "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/clientauthority"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

var ErrPeerTerminalInvalid = errors.New("invalid peer terminal tunnel configuration")

type PeerTerminalConfig struct {
	Issuer            string
	Store             config.ProfileStore
	Auth              config.AuthSource
	TLS               *tls.Config
	HTTPClient        *http.Client
	OutputQueueChunks int
	Now               func() time.Time
	// LocalMachineID is the machine the daemon runs on, if enrolled (see tailnet.AuthorityOptions).
	LocalMachineID string
	// AuthorityHealth is told whether the signed peer network configuration was accepted (nil) or refused (why).
	AuthorityHealth func(error)
	// HearsChanges reports whether this daemon currently hears the server's changes (its machine events); a dial while
	// it does not asks Paperboat first (tailnet.Authority.CatchUp). Nil: no event stream to judge by.
	HearsChanges func() bool
}

// PeerTerminalTunnel owns native client authority and sessions for the daemon.
type PeerTerminalTunnel struct {
	config         PeerTerminalConfig
	authorities    *clientauthority.Cache
	offlineAsk     offlineCredentialAsk // one Credential call shared by offline dials (dialCredential)
	nativeMu       sync.Mutex
	nativeRuntime  *cliNativeRuntime
	nativeClosed   bool
	nativeBuild    *nativeRuntimeBuild // the runtime build in flight, nil when none
	nativeBuilds   sync.WaitGroup
	lifetime       context.Context
	cancelLifetime context.CancelFunc
	warmWG         sync.WaitGroup
	// After a failed warm build, warms wait until warmRetryAt (doubling to warmRetryMax) so a refused registration
	// is not retried on every inventory refresh; opens still build on demand. Guarded by nativeMu.
	warmRetryAt time.Time
	warmDelay   time.Duration
}

const (
	warmRetryFirst = 30 * time.Second
	warmRetryMax   = 10 * time.Minute
)

func NewPeerTerminalTunnel(config PeerTerminalConfig) (*PeerTerminalTunnel, error) {
	if config.Issuer == "" || config.Store.Path == "" || config.Store.Secrets == nil || config.Auth == nil || config.TLS == nil {
		return nil, ErrPeerTerminalInvalid
	}
	if config.Now == nil {
		config.Now = func() time.Time { return serverclock.Now().UTC() }
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &PeerTerminalTunnel{config: config, authorities: clientauthority.NewCache(), lifetime: lifetime, cancelLifetime: cancel}, nil
}

// WarmMachines refreshes bounded, reusable authority metadata for online machines.
func (t *PeerTerminalTunnel) WarmMachines(ctx context.Context, machines []api.UserMachine) error {
	if t == nil || ctx == nil {
		return ErrPeerTerminalInvalid
	}
	t.nativeMu.Lock()
	if t.nativeClosed {
		t.nativeMu.Unlock()
		return net.ErrClosed
	}
	if t.nativeRuntime == nil && time.Now().Before(t.warmRetryAt) {
		t.nativeMu.Unlock()
		return nil
	}
	t.warmWG.Add(1)
	t.nativeMu.Unlock()
	defer t.warmWG.Done()
	credential, err := t.config.Auth.Credential()
	if err != nil {
		return err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	warmCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stopClose := context.AfterFunc(t.lifetime, cancel)
	defer func() { stopClose(); cancel() }()
	reachable := false
	for _, machine := range machines {
		if machine.Online && machine.InstallationGeneration > 0 && machine.State != "revoked" && machine.State != "deleted" {
			reachable = true
			break
		}
	}
	if !reachable {
		return nil
	}
	// Remote peers are authenticated by the native network bindings, so one verified local
	// identity serves every machine. The native runtime (engine, relays) starts here, at daemon start, as
	// tailscaled brings up its engine at start (~/ref/tailscale/cmd/tailscaled/tailscaled.go getLocalBackend): built
	// by the first open it cost that open ~2 s. A live runtime is reused with no admission refresh (the open that
	// needs one still asks), so later inventory refreshes add no server call.
	authority, err := t.authorities.ResolveLocal(warmCtx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	if err != nil {
		return err
	}
	_, consumed, err := t.acquireNativeRuntime(warmCtx, profile.Account.ID, profile.CLIClientSessionID, authority, func(*tailnet.Authority) bool { return true })
	if !consumed {
		authority.Clear()
	}
	t.nativeMu.Lock()
	if err != nil {
		t.warmDelay = min(max(2*t.warmDelay, warmRetryFirst), warmRetryMax)
		t.warmRetryAt = time.Now().Add(t.warmDelay)
	} else {
		t.warmDelay, t.warmRetryAt = 0, time.Time{}
	}
	t.nativeMu.Unlock()
	if err != nil {
		return err
	}
	return warmCtx.Err()
}

func (t *PeerTerminalTunnel) Close() error {
	if t == nil {
		return nil
	}
	// Cancel first: a warm build holds nativeMu until its register ends, and the lifetime aborts it at once.
	if t.cancelLifetime != nil {
		t.cancelLifetime()
	}
	t.nativeMu.Lock()
	if t.nativeClosed {
		t.nativeMu.Unlock()
		return nil
	}
	t.nativeClosed = true
	runtime := t.nativeRuntime
	t.nativeRuntime = nil
	t.nativeMu.Unlock()
	t.warmWG.Wait()
	t.nativeBuilds.Wait()
	var err error
	if runtime != nil {
		err = runtime.Close()
	}
	if t.authorities != nil {
		t.authorities.Close()
	}
	return err
}

// ReleaseNative closes the native runtime (its engine, sessions and the streams riding them) once the sign-in ended,
// so the engine stops probing and reconnecting paths for peers it can no longer authorize. The next dial after a new
// sign-in builds a fresh runtime.
func (t *PeerTerminalTunnel) ReleaseNative() {
	if t == nil {
		return
	}
	t.nativeMu.Lock()
	runtime := t.nativeRuntime
	t.nativeRuntime = nil
	t.nativeMu.Unlock()
	if runtime != nil {
		_ = runtime.Close()
	}
}

func (t *PeerTerminalTunnel) InvalidateMachine(machineID string) {
	if t != nil && machineID != "" && t.authorities != nil {
		t.authorities.InvalidateMachine(machineID)
	}
}

func (t *PeerTerminalTunnel) Dial(ctx context.Context, info resolver.ConnectInfo) (Conn, error) {
	return t.dial(ctx, info, "terminal", peerApplication{helper: func(attachCtx context.Context, message helperMessageConnection, target *resolver.TerminalTarget) (Conn, error) {
		return newInitializedHelperTerminalConn(attachCtx, message, target, t.outputQueueChunks())
	}})
}

func (t *PeerTerminalTunnel) dial(ctx context.Context, info resolver.ConnectInfo, consumer string, application peerApplication) (Conn, error) {
	if t == nil || ctx == nil || info.TargetKind != "machine" || info.MachineID == "" || info.MachineGeneration == 0 || info.Terminal == nil || info.Terminal.EnvironmentID == "" || info.Terminal.Auth.ResourceID == "" && !info.Terminal.Auth.Offline || consumer == "" || (application.helper == nil) == (application.raw == nil) || application.raw != nil && application.stream == "" || application.helper != nil && application.stream != "" {
		return nil, ErrPeerTerminalInvalid
	}
	credential, err := dialCredential(ctx, t.config.Auth, info.Terminal.Auth.Offline, &t.offlineAsk)
	if err != nil {
		return nil, err
	}
	profile, err := t.config.Store.Load(t.config.Issuer)
	if err != nil {
		return nil, err
	}
	client := api.New(t.config.Issuer, credential, t.config.HTTPClient)
	if credential.AccessToken == "" {
		// An offline dial going on without a token: the identity cache's background refresh (clientauthority
		// refreshLocal) asks the source when it sends, so it carries the refreshed token or is not sent at all. Sent
		// with no token it was answered 401, which the cache takes as a revocation and drops a good identity.
		client.SetCredentialSource(t.config.Auth)
	}
	authorityEnd := diagnostics.ReconnectStep(ctx, "local_authority")
	authority, err := t.authorities.ResolveLocal(ctx, clientauthority.Request{Store: t.config.Store, Client: client, Issuer: t.config.Issuer, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Now: t.config.Now().UTC()})
	authorityEnd(err)
	if err != nil {
		if ctx.Err() != nil {
			return nil, contextOperationError(ctx)
		}
		return nil, err
	}
	runtimeEnd := diagnostics.ReconnectStep(ctx, "runtime_acquire")
	t.nativeMu.Lock()
	reused := t.nativeRuntime != nil
	t.nativeMu.Unlock()
	runtime, consumed, err := t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, authority, hostRulesAdmission(info.Terminal, info.MachineID, peerconsumer.NetworkCapability(consumer)))
	if err != nil && reused && info.Terminal.Auth.Offline && api.Unreachable(err) {
		// The host admits this stream from its own rules and the refresh for a peer the cached document lacks cannot
		// reach Paperboat: dial on the cached document, as an offline stream always did.
		runtime, consumed, err = t.acquireNativeRuntime(ctx, profile.Account.ID, profile.CLIClientSessionID, authority, func(*tailnet.Authority) bool { return true })
	}
	runtimeEnd(err)
	if !consumed {
		authority.Clear()
	}
	if err != nil {
		return nil, &terminalTransportError{transport: "native runtime", cause: err}
	}
	connection, err := runtime.openApplication(ctx, info.MachineID, consumer, application, info.Terminal, t.config.Now)
	if err != nil {
		return nil, &terminalTransportError{transport: "native application", cause: err}
	}
	return connection, nil
}

// dialCredential is the account credential for the control requests of one dial. An offline stream needs none (the
// host admits it from its own signed rules) and the cached local identity answers while Paperboat is unreachable
// (clientauthority.Cache.ResolveLocal, F21-11), so an access token that expired during the outage, whose refresh
// cannot reach Paperboat, does not stop it. Any other credential failure (signed out, refused) still does.
//
// An offline dial never waits out a refresh it does not need: the saved token is used while it is still valid
// (StoredCredential), and an expired one gets offlineCredentialWait to refresh before the dial goes on without one, as
// if Paperboat were unreachable (dial then lets its API client ask the source per request, so a background identity
// refresh never goes out unauthenticated). P-23 (G-46 r24, support_b718d84a): late in an API outage a Mac's token
// entered its 60 s refresh window; the next pb exec waited 28.6 s in Credential's blocked refresh, its 10 s open had
// long ended, and the user got "service is not ready yet" though the peer, the relay and the token were all still good.
func dialCredential(ctx context.Context, auth config.AuthSource, offline bool, ask *offlineCredentialAsk) (config.Credential, error) {
	if !offline {
		return auth.Credential()
	}
	if stored, ok := auth.(storedCredentialSource); ok {
		credential, err := stored.StoredCredential()
		if err == nil {
			return credential, nil
		}
		var signedOut *authpkg.SignedOutError
		if errors.As(err, &signedOut) || errors.Is(err, context.Canceled) {
			return config.Credential{}, err
		}
	}
	if ask == nil {
		ask = &offlineCredentialAsk{}
	}
	call := ask.start(auth)
	wait := time.NewTimer(offlineCredentialWait)
	defer wait.Stop()
	select {
	case <-call.done:
		if call.err != nil && api.Unreachable(call.err) {
			return config.Credential{}, nil
		}
		return call.credential, call.err
	case <-wait.C:
		// The refresh is still waiting on Paperboat (or on another caller's refresh): it finishes in the background and
		// saves what it gets; this dial goes on offline.
		return config.Credential{}, nil
	case <-ctx.Done():
		return config.Credential{}, contextOperationError(ctx)
	}
}

// offlineCredentialWait bounds the refresh of an expired token in an offline dial, well inside the 10 s stream open
// (localdaemon peerStreamOpenTimeout) and the 15 s pb ssh setup. A refresh that reaches Paperboat takes well under 1 s.
var offlineCredentialWait = 3 * time.Second

// storedCredentialSource reads the saved credential without refreshing it (auth.Source.StoredCredential).
type storedCredentialSource interface {
	StoredCredential() (config.Credential, error)
}

// offlineCredentialAsk runs at most one Credential call for the offline dials of a tunnel: a dial that stops waiting
// leaves its call running (Credential takes no context), and the next dials join it instead of queueing more callers
// behind the same refresh.
type offlineCredentialAsk struct {
	mu   sync.Mutex
	call *credentialCall
}

type credentialCall struct {
	done       chan struct{}
	credential config.Credential
	err        error
}

func (a *offlineCredentialAsk) start(auth config.AuthSource) *credentialCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.call != nil {
		return a.call
	}
	call := &credentialCall{done: make(chan struct{})}
	a.call = call
	go func() {
		call.credential, call.err = auth.Credential()
		a.mu.Lock()
		a.call = nil
		a.mu.Unlock()
		close(call.done)
	}()
	return call
}

// Reuse signed, live peer authority like Tailscale's cached netmap. The new
// stream still checks its credential, scope, peer identity and revocation fence.
// Each reconnect grant has a new access-session resource ID (server
// usermachines/service_03.go); a cached peer cannot authorize that future ID.
func hostRulesAdmission(target *resolver.TerminalTarget, machineID, capability string) func(*tailnet.Authority) bool {
	if target == nil {
		return nil
	}
	if target.Auth.Offline {
		// A peer the cached document lacks (a machine shared or granted since it was fetched; ssh makes no control-plane
		// request, so nothing else refreshes it) is looked for in a fresh one before the dial fails.
		return func(network *tailnet.Authority) bool { _, err := network.Descriptor(machineID); return err == nil }
	}
	if target.Resume {
		// A re-attach names the access session it already holds; the host decides (that session's scope or its
		// standing rule), and a refusal sends the caller back to a grant. A refresh here would only delay it.
		return func(network *tailnet.Authority) bool { _, err := network.Descriptor(machineID); return err == nil }
	}
	return func(network *tailnet.Authority) bool {
		_, err := network.Descriptor(machineID)
		if err != nil {
			diagnosticlog.TryInfo("native cache admission", "reason", "descriptor_rejected", "error_type", strings.TrimPrefix(fmt.Sprintf("%T", err), "*"))
			return false
		}
		allowed := network.Allows(machineID, target.Auth.ResourceID, capability, "dial")
		// A new terminal or exec grant is not in the cached document yet; the stream dials on the standing rule
		// the host admits it by (native Session.dialStandingResource), so it waits for no refresh.
		standing := !allowed && network.DialStanding(machineID, machineID, capability) != ""
		diagnosticlog.TryInfo("native cache admission", "reason", "exact_scope_check", "allowed", allowed, "standing", standing, "capability", capability, "resource_present", target.Auth.ResourceID != "")
		return allowed || standing
	}
}

// DirectTransferStreamOpener exposes only an authorized application stream.
type DirectTransferStreamOpener interface {
	OpenTransferStream(context.Context) (net.Conn, error)
}

type peerApplicationFactory func(context.Context, helperMessageConnection, *resolver.TerminalTarget) (Conn, error)
type peerRawApplicationFactory func(context.Context, io.ReadWriteCloser) (Conn, error)

type peerApplication struct {
	helper      peerApplicationFactory
	raw         peerRawApplicationFactory
	stream      string
	operationID string
}

func (a peerApplication) authorizationHeader(target *resolver.TerminalTarget, consumer, fallbackOperation, streamID string, now time.Time) (streamauth.Header, error) {
	if target == nil || (target.Auth.Token == "") != target.Auth.Offline {
		return streamauth.Header{}, ErrPeerTerminalInvalid
	}
	operationID := a.operationID
	if operationID == "" {
		operationID = fallbackOperation
	}
	deadline, err := time.Parse(time.RFC3339, target.Auth.ExpiresAt)
	if err != nil || !deadline.After(now) {
		return streamauth.Header{}, ErrPeerTerminalInvalid
	}
	maximum := uint64(1 << 40)
	if consumer == "config_compare" {
		maximum = 220 << 20
	}
	var header streamauth.Header
	if target.Auth.Offline {
		header, err = streamauth.NewOffline(operationID, consumer, streamID, deadline, maximum)
		header.Workspace = target.Workspace
	} else {
		header, err = streamauth.New(operationID, consumer, streamID, target.Auth.Token, deadline, maximum)
	}
	if err == nil {
		header.Resumable = peerconsumer.Resumable(consumer)
		// A name the header cannot carry (Windows DOMAIN\user) is left out: the host then leaves the login to sshd.
		if consumer == "ssh" && streamauth.ValidLoginUser(target.LoginUser) {
			header.LoginUser = target.LoginUser
		}
		if consumer == "config_compare" {
			header.UsageSessionID = target.Auth.UsageSessionID
		}
	}
	return header, err
}

func (t *PeerTerminalTunnel) outputQueueChunks() int {
	if t.config.OutputQueueChunks > 0 {
		return t.config.OutputQueueChunks
	}
	return terminalOutputQueueChunks
}
