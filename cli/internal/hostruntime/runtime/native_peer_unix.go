//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	peeridentityenrollment "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/peeridentity"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesession"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/offlineaudit"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type productionNativePeerConfig struct {
	controlURL, issuer, stateRoot, machineID string
	generation                               uint64
	process                                  uint32 // this process's workerBootState.Generation
	transport                                http.RoundTripper
	identity                                 managedSSHIdentitySource
	keys                                     tailnet.NetworkKeys
	authorizer                               server.AuthorizerFactory
	serve                                    func(net.Conn) error
	transfer                                 http.Handler
	ssh                                      *managedssh.Host
	dispatch                                 *server.NativeDispatchClient
	privateCurrent                           server.NativePrivateTCPCurrent
	privateDial                              func(context.Context, nativeprivate.Binding) (net.Conn, error)
	privateUDP                               server.NativePrivateUDPOpen
	inspector                                http.Handler
	usage                                    *bandwidth.Recorder
	// offlineAudit records sessions started or refused without Paperboat (F21-11); nil refuses them.
	offlineAudit *offlineaudit.Queue
	// maintenance is Paperboat's refusal while it is under maintenance (native.Config.Maintenance).
	maintenance func(context.Context) error
	// networkEvents wakes the signed-network renewal when the server reports a peer, key or mesh membership
	// change (hostRenewalTopics). nil leaves the periodic renewal alone.
	networkEvents *machineevents.Subscription
}

type productionNativePeerService struct {
	config          productionNativePeerConfig
	mu              sync.Mutex
	cancel          context.CancelFunc
	current         *productionNativePeerGeneration
	done            chan struct{}
	lastErr         error
	cleanupErr      error
	startGeneration func(context.Context) (*productionNativePeerGeneration, error)
	inbound         native.InboundWatchdog
}

type productionNativePeerGeneration struct {
	cancel              context.CancelFunc
	owner               *native.Owner
	apps                *nativesession.Service
	errors              chan error
	identityFingerprint string
	authority           *tailnet.Authority
	// requestRefresh renews the signed network now; nil in generations built without an authority.
	requestRefresh func()
	control        tailnet.NetworkAPI
	// run, serve and region start the machine's primary listener (listenPrimary).
	run    context.Context
	serve  func(context.Context, *native.Session) error
	region *tailnet.RelayRegion
	// stopListen and listening end and await only the primary accept loop (restartListener). listenAuthority and
	// listenOwner are the listener calls listenPrimary makes; nil uses the real authority and owner.
	stopListen      context.CancelFunc
	listening       chan struct{}
	listenAuthority func(*tailnet.RelayRegion) error
	listenOwner     func(context.Context, *tailnet.RelayRegion, func(context.Context, *native.Session) error) error
	done            sync.WaitGroup
	once            sync.Once
}

// errInboundWedged ends a generation whose inbound handshakes keep timing out
// while none completes; supervise rebuilds the listener, socket and endpoints.
var errInboundWedged = errors.New("inbound peer handshakes keep timing out; rebuilding the native listener")

const productionNativePeerRestartDelay = time.Second

// productionNativePeerMaxRestartDelay bounds the wait between failing generation starts.
const productionNativePeerMaxRestartDelay = time.Minute

// nativePeerRestartDelay is the wait before the next start after failures consecutive failed
// starts: the base delay, doubling to the maximum, so a machine whose identity was revoked does
// not ask the server every second forever.
func nativePeerRestartDelay(failures int) time.Duration {
	// Jittered: machines revoked or failing together (a server deploy) do not retry together.
	return backoff.Retry(failures+1, productionNativePeerRestartDelay, productionNativePeerMaxRestartDelay)
}

var errNativePeerPending = errors.New("machine endpoint certificate is pending")

type nativePeerListenerError struct{ cause error }

func (e nativePeerListenerError) Error() string         { return "native peer listener could not start" }
func (e nativePeerListenerError) Unwrap() error         { return e.cause }
func (nativePeerListenerError) DiagnosticStage() string { return "listener_bind" }
func (nativePeerListenerError) DiagnosticCode() string  { return "native_private_failed" }

type productionNativePrivateValidator func(context.Context, nativeprivate.Binding) error

// gateNativePrivate refuses a private-access binding while gate has private.access.v1 off.
func gateNativePrivate(gate server.CapabilityGate, validator productionNativePrivateValidator) productionNativePrivateValidator {
	return func(ctx context.Context, binding nativeprivate.Binding) error {
		if gate != nil && !gate.Enabled("private.access.v1") {
			return server.ErrNativePrivateBinding
		}
		return validator(ctx, binding)
	}
}

func productionNativeCurrent(validators ...productionNativePrivateValidator) server.NativePrivateTCPCurrent {
	if len(validators) == 0 {
		return nil
	}
	validate := func(ctx context.Context, binding nativeprivate.Binding) error {
		var unavailable error
		for _, validator := range validators {
			if validator == nil {
				continue
			}
			err := validator(ctx, binding)
			if err == nil {
				return nil
			}
			if !errors.Is(err, server.ErrNativePrivateBinding) && !errors.Is(err, admission.ErrRevoked) {
				unavailable = errors.Join(unavailable, err)
			}
		}
		if unavailable != nil {
			return unavailable
		}
		return server.ErrNativePrivateBinding
	}
	return func(ctx context.Context, binding nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
		if ctx == nil {
			return time.Time{}, nil, server.ErrNativePrivateBinding
		}
		if err := validate(ctx, binding); err != nil {
			return time.Time{}, nil, err
		}
		lease, err := admission.Admit(ctx, time.Time{}, nil)
		if err != nil {
			return time.Time{}, nil, err
		}
		lease.Poll(func(checkCtx context.Context) error {
			err := validate(checkCtx, binding)
			if errors.Is(err, server.ErrNativePrivateBinding) || errors.Is(err, admission.ErrRevoked) {
				return admission.ErrRevoked
			}
			return err
		})
		revoked := lease.Context().Done()
		return binding.ExpiresAt, revoked, nil
	}
}

// bindingTCPDial gives ServeNativePrivateTCP a binding-aware dial: it dials only the stream's own signed target, which
// ServeNativePrivateTCP has decoded and admitted before it dials.
func bindingTCPDial(header streamauth.Header, dial func(context.Context, nativeprivate.Binding) (net.Conn, error)) server.NativePrivateTCPDial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		binding, err := nativeprivate.Decode([]byte(header.Target), time.Time{}) // expiry was judged at admission
		if err != nil || network != "tcp" || address != binding.TargetAddress {
			return nil, server.ErrNativePrivateBinding
		}
		return dial(ctx, binding)
	}
}

func productionNativePrivateDial(ctx context.Context, network, address string) (net.Conn, error) {
	if ctx == nil || network != "tcp" && network != "udp" {
		return nil, server.ErrNativePrivateBinding
	}
	return dialLAN(ctx, network, address)
}

func newProductionNativePeerService(config productionNativePeerConfig) (*productionNativePeerService, error) {
	if config.controlURL == "" || config.issuer == "" || config.stateRoot == "" || config.machineID == "" || config.generation == 0 || config.transport == nil || config.identity == nil || config.keys == nil || (config.dispatch == nil && (config.authorizer == nil || config.serve == nil || config.transfer == nil)) {
		return nil, ErrProductionInvalid
	}
	service := &productionNativePeerService{config: config}
	service.startGeneration = service.buildGeneration
	return service, nil
}

func (s *productionNativePeerService) Start(ctx context.Context) error {
	s.mu.Lock()
	if ctx == nil || s.cancel != nil {
		s.mu.Unlock()
		return ErrProductionInvalid
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	s.lastErr = nil
	s.cleanupErr = nil
	s.mu.Unlock()
	generation, err := s.startGeneration(runCtx)
	if err != nil {
		if runCtx.Err() == nil && transientNativePeerStart(err) {
			s.recordPeerState(runCtx, nil, err)
			// Keep initial control or approval failure under the same bounded
			// supervisor as later failures. No listener exists until admission passes.
			go s.supervise(runCtx, nil)
			return nil
		}
		cancel()
		s.mu.Lock()
		s.cancel = nil
		close(s.done)
		s.done = nil
		s.lastErr = err
		s.mu.Unlock()
		return err
	}
	s.recordPeerState(runCtx, generation, nil)
	go s.supervise(runCtx, generation)
	return nil
}

// Approval and transient control failures keep the existing supervisor alive.
// Invalid identity, protocol, or authorization still fails startup closed.
// A peer network the server refuses to configure (the account's configuration is too large, or the
// key generation moved during registration) leaves only peer networking down: the carrier keeps
// serving exec, terminals and temporary tunnels through the edge and retries peer networking. Exiting instead
// stopped every fresh pair on a large account (2026-10-22).
// A rejected machine credential (401: the machine was removed or revoked) is the same: the carrier
// stays up with no peer listener until `pb pair` replaces the credential, like tailscaled's
// NeedsLogin (~/ref/tailscale/ipn/ipnlocal/local.go). Exiting killed the network service mid-update
// and made its rollback fail too (2026-11-26).
func transientNativePeerStart(err error) bool {
	// A removed or revoked machine (credential renewal refused) keeps the carrier up with no network, as an API 401
	// does: install and recovery need its control pipe, and a carrier that exited left the machine impossible to
	// reinstall.
	if errors.Is(err, errNativePeerPending) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, enrollment.ErrRenewalRefused) ||
		// A request held by the local backoff after a 401 carries the same denial without being an *APIError.
		errors.Is(err, clientapi.ErrUnauthenticated) {
		return true
	}
	var response *clientapi.APIError
	if errors.As(err, &response) {
		return response.Status == 401 || response.Status == 408 || response.Status == 429 || response.Status >= 500 ||
			response.Status == 409 && (response.Code == "peer_network_too_large" || response.Code == "peer_network_conflict")
	}
	var refused *peeridentityenrollment.StatusError
	if errors.As(err, &refused) {
		// The peer-identity endpoints answer a revoked machine 401 machine_identity_invalid; like the API 401 above it
		// keeps the worker up (NeedsLogin). Failing here killed the host child in a loop and rolled updates back.
		return refused.Status == 401 || refused.Transient()
	}
	var network interface {
		Timeout() bool
		Temporary() bool
	}
	return errors.As(err, &network) && (network.Timeout() || network.Temporary())
}

func (s *productionNativePeerService) buildGeneration(ctx context.Context) (*productionNativePeerGeneration, error) {
	tlsConfig, relayTLS, self, err := loadNativePeerTLS(s.config.stateRoot, s.config.machineID, s.config.generation)
	if err != nil {
		return nil, err
	}
	authority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: clientconfig.ProfileStore{Path: filepath.Join(s.config.stateRoot, "peer-network"), Secrets: clientconfig.FileSecretStore{Dir: filepath.Join(s.config.stateRoot, "peer-network", "secrets")}}, Issuer: s.config.issuer, Self: self, Keys: s.config.keys, SingleEndpointStore: true, Process: s.config.process})
	if err != nil {
		return nil, err
	}
	api := clientapi.New(s.config.controlURL, clientconfig.Credential{}, &http.Client{Transport: s.config.transport, Timeout: 15 * time.Second})
	api.SetMachineAuth(s.config.identity)
	var control tailnet.NetworkAPI = api
	request, cancelRequest := context.WithTimeout(ctx, 15*time.Second)
	err = authority.RestoreOrRegister(request, control)
	cancelRequest()
	if err != nil {
		_ = authority.Close()
		return nil, err
	}
	regions, err := authority.ConfigureRegionalRelays(relayTLS)
	if err != nil {
		_ = authority.Close()
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	usage := s.config.usage
	s.inbound.Reset()
	generationErrors := make(chan error, 3)
	owner, err := native.NewOwner(withUsage(usage, native.Config{Authority: authority, Inbound: &s.inbound, TLS: tlsConfig, AdmitOffline: offlineAdmission(s.config.offlineAudit, s.paperboatAnswering), Maintenance: s.config.maintenance, Observe: func(event native.Event) {
		if trip, next := s.inbound.Observe(event); trip {
			diagnosticlog.TryInfo("native inbound watchdog", "stage", "rebuild", "next_window", next.String())
			select {
			case generationErrors <- errInboundWedged:
			default:
			}
		}
		if event.Err == nil {
			return
		}
		switch event.Kind {
		case "accept_failed":
			// These workers have no foreground caller to own their final failure.
			if errorreport.ProjectFault(ctx, "paperboat-daemon", "peer_stream", "peer_connect", "native_private_failed", event.Err).Outcome == "canceled" {
				return
			}
			errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "peer_stream", "peer_connect", "native_private_failed", event.Err)
		case "serve_failed":
			if errorreport.ProjectFault(ctx, "paperboat-daemon", "peer_stream", "lifecycle", "service_failed", event.Err).Outcome == "canceled" {
				return
			}
			errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "peer_stream", "lifecycle", "service_failed", event.Err)
		case "dial_failed":
			if errorreport.ProjectFault(ctx, "paperboat-daemon", "peer_stream", "peer_connect", "native_private_failed", event.Err).Outcome == "canceled" {
				return
			}
			errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "peer_stream", "peer_connect", "native_private_failed", event.Err)
		}
	}, RefreshAuthority: func(refreshCtx context.Context) error {
		request, cancel := context.WithTimeout(refreshCtx, 15*time.Second)
		defer cancel()
		return authority.RefreshForAdmission(request, control)
	}, CatchUp: func(ctx context.Context) {
		authority.CatchUp(ctx, control, s.config.networkEvents == nil || s.config.networkEvents.Healthy())
	}, RequestRefresh: authority.RequestUrgentRefresh}))
	if err != nil {
		_ = authority.Close()
		return nil, err
	}
	appsConfig := nativesession.Config{Authorize: s.inspectorNetworkAuthorizer(), ObserveFailure: func(serveCtx context.Context, kind nativesession.FailureKind, err error) {
		stage, code := "lifecycle", "service_failed"
		if kind == nativesession.FailureTransfer {
			stage, code = "delivery", "file_transfer_failed"
		}
		errorreport.Current().CaptureFailure(serveCtx, "paperboat-daemon", "peer_stream", stage, code, err)
	}, ServeTransfer: func(serveCtx context.Context, connection net.Conn) error {
		return server.ServeHTTPConnection(serveCtx, connection, s.config.transfer)
	}, ServeStream: s.serveStream}
	if s.config.dispatch != nil {
		appsConfig.Authorize = s.config.dispatch.Authorize
		appsConfig.ServeAuthorizedTransfer = s.serveStream
		appsConfig.ServeTransfer = nil
	}
	apps, err := nativesession.New(appsConfig)
	if err != nil {
		return nil, errors.Join(err, owner.Close())
	}
	runCtx, cancel := context.WithCancel(ctx)
	generation := &productionNativePeerGeneration{cancel: cancel, owner: owner, apps: apps, errors: generationErrors, identityFingerprint: self.QUICCertificateFingerprint, authority: authority, requestRefresh: authority.RequestUrgentRefresh, control: control}
	if len(regions) != 0 {
		generation.region = regions[0]
	}
	generation.run = runCtx
	generation.serve = func(serveCtx context.Context, session *native.Session) error {
		return apps.Serve(nativePeerApplicationContext(serveCtx, ctx), session)
	}
	if err := generation.listenPrimary(); err != nil {
		cancel()
		return nil, errors.Join(err, owner.Close())
	}
	generation.done.Add(1)
	go func() {
		defer safego.Report()
		defer generation.done.Done()
		generation.errors <- authority.Run(runCtx, control)
	}()
	relayTimes := workerRelayWatcher(authority, api, s.config.machineID)
	generation.done.Add(1)
	go func() {
		defer safego.Report()
		defer generation.done.Done()
		relayTimes.Run(runCtx)
	}()
	return generation, nil
}

// listenPrimary serves the machine's primary network: the enrolled identity's
// listener that registration, endpoint reports and peers without an offer reach.
func (g *productionNativePeerGeneration) listenPrimary() error {
	listenAuthority := g.listenAuthority
	if listenAuthority == nil {
		listenAuthority = func(region *tailnet.RelayRegion) error {
			_, err := g.authority.Listen(region)
			return err
		}
	}
	if err := listenAuthority(g.region); err != nil {
		return nativePeerListenerError{cause: err}
	}
	listenOwner := g.listenOwner
	if listenOwner == nil {
		listenOwner = g.owner.Listen
	}
	listen, stop := context.WithCancel(g.run)
	listening := make(chan struct{})
	g.stopListen, g.listening = stop, listening
	g.done.Add(1)
	go func() {
		defer safego.Report()
		defer g.done.Done()
		defer close(listening)
		err := listenOwner(listen, g.region, g.serve)
		if listen.Err() != nil && g.run.Err() == nil {
			return // restartListener ended it and starts the next loop, which replaces any failure here
		}
		g.errors <- err
	}()
	return nil
}

// restartListener replaces only the primary accept loop and asks for a renewal
// now; established sessions, outbound dials and the socket stay. Prior art:
// tailscale magicsock Rebind+ReSTUN keeps WireGuard sessions across a rebind.
func (g *productionNativePeerGeneration) restartListener() error {
	g.stopListen()
	<-g.listening
	if g.requestRefresh != nil {
		g.requestRefresh() // renew now even when the last renewal succeeded
	}
	return g.listenPrimary()
}

// The native owner supplies its own cancellation lifetime. Lend the daemon's
// diagnostic metadata without replacing that lifetime or closing its recorder.
func nativePeerApplicationContext(serveCtx, daemonCtx context.Context) context.Context {
	if diagnostics.FromContext(serveCtx) == nil {
		if local := diagnostics.FromContext(daemonCtx); local != nil {
			serveCtx = diagnostics.WithRecorder(serveCtx, local)
		}
	}
	if supportref.FromContext(serveCtx) == "" {
		if reference := supportref.FromContext(daemonCtx); reference != "" {
			serveCtx = supportref.WithContext(serveCtx, reference)
		}
	}
	return serveCtx
}

func (g *productionNativePeerGeneration) stop() error {
	var result error
	g.once.Do(func() {
		diagnosticlog.TryInfo("carrier shutdown", "stage", "generation_cancel")
		if g.cancel != nil {
			g.cancel()
		}
		if g.owner != nil {
			diagnosticlog.TryInfo("carrier shutdown", "stage", "owner_close")
			result = g.owner.Close()
			diagnosticlog.TryInfo("carrier shutdown", "stage", "owner_complete", "failed", result != nil)
		}
		g.done.Wait()
		diagnosticlog.TryInfo("carrier shutdown", "stage", "workers_complete")
		if g.apps != nil {
			g.apps.Wait()
			diagnosticlog.TryInfo("carrier shutdown", "stage", "applications_complete")
		}

	})
	return result
}

func (s *productionNativePeerService) supervise(ctx context.Context, generation *productionNativePeerGeneration) {
	defer safego.Report()
	identityCheck := time.NewTicker(30 * time.Second) // a local read of the identity, no request
	defer identityCheck.Stop()
	defer func() {
		var cleanupErr error
		if generation != nil {
			cleanupErr = generation.stop()
		}
		s.mu.Lock()
		s.current = nil
		s.cancel = nil
		s.cleanupErr = errors.Join(s.cleanupErr, cleanupErr)
		close(s.done)
		s.mu.Unlock()
	}()
	if generation == nil {
		// Initial approval uses the same bounded retry loop as a renewed
		// certificate. Cancellation interrupts the wait and closes done.
		timer := time.NewTimer(productionNativePeerRestartDelay)
		defer timer.Stop()
		failures := 0
		for generation == nil {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			next, err := s.startGeneration(ctx)
			s.recordPeerState(ctx, next, err)
			if err == nil {
				generation = next
				continue
			}
			failures++
			timer.Reset(nativePeerRestartDelay(failures))
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-generation.errors:
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errInboundWedged) {
				needed, trips := s.inbound.CommitRebuild()
				if !needed {
					continue // an accept landed after the trip: keep its session
				}
				if trips == 1 && generation.stopListen != nil {
					// First trip: replace only the accept loop. A trip again with
					// no accept since escalates to the full rebuild below.
					diagnosticlog.TryInfo("native inbound watchdog", "stage", "listener_restart")
					s.inbound.Reset() // reopen admission before the new loop takes a handshake
					restartErr := generation.restartListener()
					if restartErr == nil {
						continue
					}
					err = restartErr
				}
			}
			if err == nil {
				err = errors.New("native peer worker stopped unexpectedly")
			}
			s.recordPeerState(ctx, nil, err)
			stopErr := generation.stop()
			if stopErr != nil {
				errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "peer_identity", "component_shutdown", "service_failed", stopErr)
			}
			s.mu.Lock()
			s.lastErr = errors.Join(s.lastErr, stopErr)
			s.mu.Unlock()
		case <-s.config.networkEvents.Changed():
			if generation.authority != nil {
				generation.authority.ChangeAnnounced()
			}
			if generation.requestRefresh != nil {
				generation.requestRefresh()
			}
			// A renewal, not a restart: falling through rebuilt the engine (new port, every open exec, ssh,
			// terminal and inspect dropped) on each peer or inventory event, e.g. a temporary tunnel being created.
			continue
		case <-identityCheck.C:
			fingerprint, err := s.currentIdentityFingerprint()
			if err == nil && fingerprint == generation.identityFingerprint {
				continue
			}
			if err == nil {
				err = errors.New("native endpoint identity changed")
				s.recordPeerEvent(ctx, "identity_renewed")
			} else {
				s.recordPeerState(ctx, nil, err)
			}
			s.mu.Lock()
			s.lastErr = err
			s.mu.Unlock()
			stopErr := generation.stop()
			if stopErr != nil {
				errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "peer_identity", "component_shutdown", "service_failed", stopErr)
			}
			s.mu.Lock()
			s.lastErr = errors.Join(s.lastErr, stopErr)
			s.mu.Unlock()
		}
		timer := time.NewTimer(productionNativePeerRestartDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for failures := 1; ; failures++ {
			next, err := s.startGeneration(ctx)
			s.recordPeerState(ctx, next, err)
			if err == nil {
				generation = next
				break
			}
			timer.Reset(nativePeerRestartDelay(failures))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

// Publish transitions rather than every retry. The retained error remains the
// original typed cause; diagnostic comparison uses only bounded safe metadata.
// Publish the active generation before any reader or observer can see recovery.
func (s *productionNativePeerService) recordPeerState(
	ctx context.Context, generation *productionNativePeerGeneration, err error,
) {
	s.mu.Lock()
	previous := s.lastErr
	if err == nil {
		s.current = generation
	}
	s.lastErr = err
	s.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		if previous != nil {
			s.recordPeerEvent(ctx, "recovered")
		}
		return
	}
	if errors.Is(err, errNativePeerPending) {
		if !errors.Is(previous, errNativePeerPending) {
			s.recordPeerEvent(ctx, "approval_pending")
		}
		return
	}
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "peer_identity", "peer_authority", "peer_authority_failed", err)
	if fault.Stage == "listener_accept" && errors.Is(err, net.ErrClosed) {
		// Only this process closes the listener (the authority dropped or replaced its network). supervise still
		// rebuilds it, and a rebuild that fails is reported.
		s.recordPeerEvent(ctx, "stopped")
		return
	}
	if previous != nil && !errors.Is(previous, errNativePeerPending) {
		prior := errorreport.ProjectFault(ctx, "paperboat-daemon", "peer_identity", "peer_authority", "peer_authority_failed", previous)
		if fault.Stage == prior.Stage && fault.Code == prior.Code && fault.Cause == prior.Cause && fault.Errno == prior.Errno && fault.HTTPStatus == prior.HTTPStatus {
			return
		}
	}
	// A refusal made locally and already explained (a revoked identity waiting out its backoff) is not captured.
	if diagnosticlog.QuietFailure(err) {
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "peer_identity", "peer_authority", "peer_authority_failed", err)
		return
	}
	errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "peer_identity", "peer_authority", "peer_authority_failed", err)
}

func (s *productionNativePeerService) recordPeerEvent(ctx context.Context, code string) {
	outcome := "success"
	if code == "approval_pending" {
		outcome = "rejected"
	}
	errorreport.Current().Lifecycle(ctx, "access", "peer_identity", code, outcome)
	if local := diagnostics.FromContext(ctx); local != nil {
		_ = local.RecordWithSupportReference("peer_authority", code, "info", supportref.FromContext(ctx), map[string]string{
			"component": "paperboat-daemon", "operation": "peer_identity",
		})
	}
}

// LastError exposes only the typed/runtime error retained by the service. It
// never includes network configuration or endpoint key material.
func (s *productionNativePeerService) LastError() error {
	if s == nil {
		return ErrProductionInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// paperboatAnswering reports whether Paperboat answers: false once a renewal failed or the machine-event stream
// is down (renewals are rare when nothing changes; the host then runs offline on its last verified rules).
func (s *productionNativePeerService) paperboatAnswering() bool {
	s.mu.Lock()
	generation := s.current
	s.mu.Unlock()
	events := s.config.networkEvents == nil || s.config.networkEvents.Healthy()
	return events && generation != nil && generation.authority != nil && !generation.authority.OutOfSync()
}

// PathEligibility reports which kind of path carries the peer endpointID's traffic to this host and a
// channel closed once it changes or ctx ends (tailnet.Authority.PathEligibility). A receiver refuses an
// Unlimited file transfer while it is a hosted relay (PLAN 3b "File transfer modes").
func (s *productionNativePeerService) PathEligibility(ctx context.Context, endpointID string) (tailnet.PathKind, <-chan struct{}) {
	s.mu.Lock()
	generation := s.current
	s.mu.Unlock()
	if generation == nil || generation.authority == nil {
		return tailnet.PathNone, closedWhenDone(ctx)
	}
	return generation.authority.PathEligibility(ctx, endpointID)
}

// closedWhenDone is a change channel for a peer engine that is not running: it closes with ctx.
func closedWhenDone(ctx context.Context) <-chan struct{} {
	changed := make(chan struct{})
	go func() { <-ctx.Done(); close(changed) }()
	return changed
}

func (s *productionNativePeerService) currentIdentityFingerprint() (string, error) {
	endpoint, err := runtimeEnvironmentEndpoint(s.config.stateRoot)
	if err != nil || endpoint.Generation != s.config.generation {
		return "", errors.Join(ErrProductionInvalid, err)
	}
	certificate, err := endpointidentity.Verify(endpoint.Certificate, endpoint.RootPublicKey, endpointidentity.Expected{Role: endpointidentity.RoleMachine, EndpointID: s.config.machineID, Generation: endpoint.Generation}, serverclock.Now().UTC())
	if err != nil {
		return "", errors.Join(ErrProductionInvalid, err)
	}
	return certificate.Fingerprint(), nil
}

// Quiesce refuses new streams once none is open and waits for the admitted ones (nativesession.Service.Quiesce), so a
// retiring worker exits without cutting one.
func (s *productionNativePeerService) Quiesce(ctx context.Context) error {
	s.mu.Lock()
	generation := s.current
	s.mu.Unlock()
	if generation == nil || generation.apps == nil {
		return nil
	}
	return generation.apps.Quiesce(ctx)
}

// reportLostPeerTerminal records a terminal stream that the network or the other device ended, which the worker behind
// this carrier sees only as a closed connection. The worker records what the host itself refused.
func reportLostPeerTerminal(ctx context.Context, terminal string, started time.Time, err error) {
	if native.StreamGivenUp(err) {
		return
	}
	switch reason := errorreport.LinkEndReason(err); reason {
	case "no_reply", "other_process", "reset", "refused":
		errorreport.Current().CaptureLinkLoss(ctx, terminal, errorreport.LinkLoss{Reason: reason, Path: native.PathFromContext(ctx), Up: time.Since(started), Silent: -1}, err)
	}
}

func (s *productionNativePeerService) serveStream(ctx context.Context, header streamauth.Header, stream net.Conn) (serveErr error) {
	if s.config.dispatch != nil && header.Consumer == "terminal" {
		started := time.Now()
		defer func() { reportLostPeerTerminal(ctx, header.OperationID, started, serveErr) }()
	}
	if s.config.dispatch != nil && header.Consumer != "ssh" {
		var remote net.Conn
		var err error
		if offline, ok := stream.(*native.OfflineConn); ok {
			// An offline session carries no credential for the worker to verify: forward the peer this carrier admitted from
			// its signed scopes (F21-11).
			accountID, endpointID, _, _, _ := offline.OfflinePeer()
			remote, err = s.config.dispatch.OpenOffline(ctx, header, server.NativeDispatchOfflinePeer{AccountID: accountID, EndpointID: endpointID, PaperboatAnswering: s.paperboatAnswering()})
		} else if resume, ok := stream.(server.ResumePeerConn); ok {
			// A resume has no credential for the worker to verify: forward the peer this carrier admitted.
			accountID, endpointID, _, _, standing := resume.ResumePeer()
			remote, err = s.config.dispatch.OpenResume(ctx, header, server.NativeDispatchResumePeer{AccountID: accountID, EndpointID: endpointID, Standing: standing})
		} else {
			remote, err = s.config.dispatch.Open(ctx, header)
		}
		if err != nil {
			// The worker refused the stream or is down: the client is refused, so is its flow.
			bandwidth.MarkDenied(stream, dispatchDenial(err))
			return err
		}
		defer remote.Close()
		if header.Consumer == "private_tcp" || header.Consumer == "private_udp" {
			// The worker refused the route: log it on the stream this carrier metered.
			remote = server.ObservePrivateTCPRefusal(remote, func(reason string) { bandwidth.MarkDenied(stream, reason) })
		}
		stop := context.AfterFunc(ctx, func() { _ = remote.Close(); _ = stream.Close() })
		defer stop()
		if header.Consumer == "private_udp" {
			return server.BridgeNativePrivateUDP(stream, remote, native.DatagramsFromContext(ctx), udpflow.IDOf(header.StreamID), server.CountPrivateUDP(stream, header.MaximumBytes))
		}
		return server.BridgeNativeDispatch(stream, remote)
	}

	switch header.Consumer {
	case "inspector":
		return s.serveInspector(ctx, header, stream)
	case "terminal", "exec", "config_compare", "recording", peerconsumer.TerminalDetails:
		if offline, ok := stream.(*native.OfflineConn); ok {
			stream = answeringOfflineConn{OfflineConn: offline, answering: s.paperboatAnswering()}
		}
		return s.config.serve(stream)
	case "ssh":
		reason, err := s.serveSSH(ctx, header, stream)
		if reason != "" {
			metered := stream
			if offline, ok := stream.(*native.OfflineConn); ok {
				metered = offline.Conn // the offline wrapper sits outside the metered stream
			}
			bandwidth.MarkDenied(metered, reason)
		}
		return err
	case "private_tcp":
		if s.config.privateCurrent == nil || s.config.privateDial == nil {
			return ErrProductionInvalid
		}
		return server.ServeNativePrivateTCP(ctx, header, stream, s.config.privateCurrent, bindingTCPDial(header, s.config.privateDial))
	case "private_udp":
		mux := native.DatagramsFromContext(ctx)
		if s.config.privateCurrent == nil || s.config.privateUDP == nil || mux == nil {
			return ErrProductionInvalid
		}
		return server.ServeNativePrivateUDP(ctx, header, stream, mux, s.config.privateCurrent, s.config.privateUDP, server.CountPrivateUDP(stream, header.MaximumBytes))
	default:
		return ErrProductionInvalid
	}
}

// answeringOfflineConn tells the server whether Paperboat answered when this carrier admitted the stream, as a
// worker's dispatchOfflineConn does. Without it the server treats every standing-rule exec as offline and
// reports "ENV needs Paperboat online" while Paperboat is reachable.
type answeringOfflineConn struct {
	*native.OfflineConn
	answering bool
}

func (c answeringOfflineConn) PaperboatAnswering() bool { return c.answering }

// dispatchDenial is the flow log's reason for a stream the worker did not open: revoked when its authority was
// withdrawn, else unavailable (the worker refused it or is down).
func dispatchDenial(err error) string {
	if errors.Is(err, admission.ErrRevoked) {
		return "revoked"
	}
	return "unavailable"
}

// withUsage points the owner's stream metering and refusal log at the host's usage recorder.
func withUsage(usage *bandwidth.Recorder, config native.Config) native.Config {
	config.MeterIncoming = func(conn net.Conn, binding native.MeterBinding) net.Conn {
		return usage.Wrap(conn, bandwidth.Binding{AccessSessionID: binding.AccessSessionID, StreamID: binding.StreamID, Consumer: binding.Consumer, PeerAccountID: binding.PeerAccountID, SessionAccountID: binding.SessionAccountID, PeerEndpointID: binding.PeerEndpointID, Target: binding.Target, Workspace: binding.Workspace, Exit: binding.Exit, Reverse: binding.Reverse, Session: binding.Session}, binding.Carriage)
	}
	config.DenyIncoming = func(denied native.DeniedStream) {
		usage.Denied(denied.PeerAccountID, denied.PeerEndpointID, denied.Consumer, denied.Target, denied.Reason, denied.Carriage)
	}
	return config
}

// serveSSH serves one managed SSH stream; a refusal also returns its flow-log reason (unavailable when this host
// cannot serve SSH now, else sshDenial's).
func (s *productionNativePeerService) serveSSH(ctx context.Context, header streamauth.Header, stream net.Conn) (string, error) {
	if s.config.dispatch != nil {
		target, err := s.config.dispatch.SSHTarget(ctx)
		if err == nil && s.config.ssh != nil {
			_, err = s.config.ssh.ReconcileSourceTarget(ctx, target.Generation, target.Port, target.SourceSHA256)
		}
		if err != nil {
			managedssh.RefuseUnserved(stream, managedssh.RefusedUnavailable, err)
			return native.DenyUnavailable, err
		}
	}
	if s.config.ssh == nil {
		managedssh.RefuseUnserved(stream, managedssh.RefusedUnavailable, ErrProductionInvalid)
		return native.DenyUnavailable, ErrProductionInvalid
	}
	if peer, ok := native.PeerFromContext(ctx); ok {
		// Every SSH stream is admitted from the host's signed rules (D1); it is offline only while the host
		// has not heard from Paperboat past its signed network's refresh hint.
		offline := header.Offline && !s.paperboatAnswering()
		ctx = managedssh.WithPeer(ctx, managedssh.Peer{AccountID: peer.AccountID, EndpointID: peer.EndpointID, OperationID: header.OperationID, Offline: offline})
	}
	if header.LoginUser != "" {
		ctx = managedssh.WithLoginUser(ctx, header.LoginUser)
	}
	target, ok := s.config.ssh.AwaitTarget(ctx)
	if !ok {
		s.config.ssh.Refused(ctx, stream, 0, managedssh.RefusedNotSetUp)
		return native.DenyUnavailable, managedssh.ErrSSHHostStale
	}
	_, err := s.config.ssh.Serve(ctx, target.Generation, stream)
	return sshDenial(err), err
}

// sshDenial is the flow-log reason when managed SSH refused an admitted stream: a login user the machine's Remote
// Login does not allow, a peer whose access was revoked, or SSH not set up here. Other failures are not refusals ("").
func sshDenial(err error) string {
	switch {
	case errors.Is(err, managedssh.ErrSSHHostStale):
		return native.DenyUnavailable
	case errors.Is(err, managedssh.ErrSSHLoginNotAllowed):
		return native.DenyLoginNotAllowed
	case errors.Is(err, managedssh.ErrSSHAccessRevoked):
		return native.DenyRevoked
	}
	return ""
}

func (s *productionNativePeerService) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.done == nil {
		s.mu.Unlock()
		return nil
	}
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
		s.mu.Lock()
		err := s.cleanupErr
		s.mu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func nativeNetworkAuthorizer(factory server.AuthorizerFactory) func(context.Context, streamauth.Header) (string, error) {
	authorize := server.CredentialStreamAuthorizer(factory)
	return func(ctx context.Context, header streamauth.Header) (string, error) {
		value, err := authorize(ctx, header)
		if err != nil {
			return "", err
		}
		// Signed network scopes name the verified access session. JournalBinding
		// is a separate stable hash for operation replay and is never a grant ID.
		if value.ResourceID == "" {
			return "", tailnet.ErrAdmission
		}
		return value.ResourceID, nil
	}
}
