package tunnellease

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

var (
	ErrMachineLeaseRuntimeInvalid = errors.New("invalid machine tunnel runtime")
	ErrMachineLeaseRuntimeClosed  = errors.New("machine tunnel runtime is closed")
	// ErrLeaseEndpointsNotServed means this machine's agent holds no runtime carrier whose
	// edges serve tunnel endpoints, so the temporary tunnel has nowhere to run.
	ErrLeaseEndpointsNotServed = errors.New("this machine's agent is not serving temporary tunnels yet; check `pb status` and retry")
)

// MachineLeaseRuntimeConfig is the production composition boundary for a
// local CLI or host runtime. ControlURL and StateRoot are explicit because
// neither the edge endpoint nor the machine credential may be inferred from a
// tunnel target or owner-session nonce.
type MachineLeaseRuntimeConfig struct {
	ControlURL string
	StateRoot  string
	RunContext context.Context

	Transport       http.RoundTripper
	Carrier         connector.DataCarrierPoolConfig
	TLSLeafLifetime time.Duration
	SessionFactory  DataCarrierSessionSourceFactory

	QueueDepth         int
	OriginDial         LeaseOriginDialer
	OriginDialTimeout  time.Duration
	OriginCloseTimeout time.Duration
	ObserveStreamError func(error)
	// Inspector and Registry thread the daemon's shared capture store and
	// replay bindings into ephemeral carriers. Nil disables capture/replay.
	Inspector     *inspector.Store
	Registry      *inspector.Registry
	InspectorHTTP tunnelmanager.AuthenticatedInspectorHTTP
	// InboxPath is the machine's Inbox folder, served by "file" temporary tunnels (shared Inbox files).
	InboxPath func() (string, error)
	// PrivateRoutesEvents ends the accessor snapshot reuse: a pushed route change refetches at once and,
	// while the event stream is healthy, an unchanged snapshot is not refetched every second.
	PrivateRoutesEvents *machineevents.Subscription
}

// MachineLeaseRuntime owns one authenticated machine carrier source and
// one route hub registry. Multiple tunnel routes created through the same
// runtime therefore share the machine identity/carrier safely; stopping one
// route only drops its own reference.
type MachineLeaseRuntime struct {
	sessions  *MachineAttachmentSessionSource
	private   *PrivateAccessSource
	auth      *machinecontrol.Source
	machineID string

	// route is the template for a tunnel route served on one of the agent's runtime carriers
	// (PLAN 3a); agent is set by BindAgentCarriers.
	route DataCarrierLeaseCarrierConfig

	mu     sync.Mutex
	closed bool
	refs   int
	agent  AgentCarriers
}

// NewMachineLeaseRuntime validates the local registration before creating
// any network-facing client. A registration for another server is rejected so
// machine proofs and carrier admissions cannot cross environments.
func NewMachineLeaseRuntime(config MachineLeaseRuntimeConfig) (*MachineLeaseRuntime, error) {
	if config.RunContext == nil || !filepath.IsAbs(strings.TrimSpace(config.StateRoot)) {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	control, err := url.Parse(strings.TrimSpace(config.ControlURL))
	if err != nil || control.Scheme != "https" || control.Hostname() == "" || control.User != nil || control.RawQuery != "" || control.Fragment != "" || control.Path != "" && control.Path != "/" {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	store, err := identity.Open(identity.Config{StateRoot: config.StateRoot})
	if err != nil {
		return nil, fmt.Errorf("%w: open identity: %w", ErrMachineLeaseRuntimeInvalid, err)
	}
	registration, err := store.Registration()
	if err != nil {
		return nil, fmt.Errorf("%w: read local registration: %w", ErrMachineLeaseRuntimeInvalid, err)
	}
	if registration.MachineID == "" || registration.ServerURL != control.String() {
		return nil, fmt.Errorf("%w: local registration does not match control server", ErrMachineLeaseRuntimeInvalid)
	}
	auth, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: control.String(), StateRoot: config.StateRoot, Transport: config.Transport})
	if err != nil {
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	browserIngress, err := tunnelmanager.NewBrowserIngressAuthority(control.String(), auth, config.Transport)
	if err != nil {
		return nil, err
	}
	grantClient, err := newPrivateAccessGrantClient(control.String(), auth, config.Transport)
	if err != nil {
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	privateAccess, err := newPrivateAccessSource(grantClient)
	if err != nil {
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	sessions, err := NewMachineAttachmentSessionSource(MachineAttachmentSessionSourceConfig{
		StateRoot: config.StateRoot,
		Carrier:   config.Carrier, TLSLeafLifetime: config.TLSLeafLifetime, SessionFactory: config.SessionFactory,
	})
	if err != nil {
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	discovery, err := newAccessorDiscoveryClient(control.String(), auth, config.Transport)
	if err == nil {
		discovery.events = config.PrivateRoutesEvents
	}
	if err != nil {
		_ = sessions.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	if err = privateAccess.configureAccessor(discovery, sessions); err != nil {
		_ = sessions.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	route := DataCarrierLeaseCarrierConfig{
		DialOrigin: config.OriginDial, OriginDialTimeout: config.OriginDialTimeout,
		OriginCloseTimeout: config.OriginCloseTimeout, ObserveStreamError: config.ObserveStreamError,
		BrowserIngress: browserIngress, BrowserRouteGeneration: endpointRouteRevision,
		Inspector: config.Inspector, Registry: config.Registry, InspectorHTTP: config.InspectorHTTP,
		InboxPath: config.InboxPath,
	}
	return &MachineLeaseRuntime{sessions: sessions, private: privateAccess, auth: auth, machineID: registration.MachineID, route: route}, nil
}

// attachPrivate lets this machine's own browser reach its temporary tunnel through the local private access proxy, over the
// hub's runtime carrier, for as long as the temporary tunnel is private.
func (r *MachineLeaseRuntime) attachPrivate(hub *DataCarrierLeaseHub, currentLease func() Lease) (func(), error) {
	if r.private == nil {
		return func() {}, nil
	}
	return r.private.registerEndpoint(currentLease, hub)
}

// agentAnswerWait bounds how long a new temporary tunnel waits for the agent's first attachment answer
// after a host start.
const agentAnswerWait = 15 * time.Second

// endpointRouteRevision is the revision of a temporary tunnel's one endpoint route; the server never
// changes a temporary tunnel's route.
const endpointRouteRevision = 1

// BindAgentCarriers makes every later temporary tunnel an endpoint route on the agent's runtime carriers
// (PLAN 3a).
func (r *MachineLeaseRuntime) BindAgentCarriers(agent AgentCarriers) error {
	if r == nil || agent == nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.agent != nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	r.agent = agent
	return nil
}

// NewCarrier creates a temporary tunnel's endpoint route on the agent's runtime carriers. The target is
// checked at composition time for a useful typed error, while the server
// remains authoritative for the lease target and access mode.
func (r *MachineLeaseRuntime) NewCarrier(ctx context.Context, target LeaseTarget, machineID, ownerSessionID string) (Carrier, error) {
	if r == nil || ctx == nil || strings.TrimSpace(machineID) == "" || !validAttachmentID(strings.TrimSpace(ownerSessionID)) {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	if err := validateAttachmentTarget(target); err != nil {
		return nil, errors.Join(ErrMachineLeaseRuntimeInvalid, err)
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrMachineLeaseRuntimeClosed
	}
	if machineID != r.machineID {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: machine identity differs from registration", ErrMachineLeaseRuntimeInvalid)
	}
	r.refs++
	agent := r.agent
	r.mu.Unlock()
	served := false
	if agent != nil {
		waitCtx, cancelWait := context.WithTimeout(ctx, agentAnswerWait)
		served = agent.EndpointsServed(waitCtx)
		cancelWait()
	}
	if !served {
		_ = r.release(ctx)
		return nil, ErrLeaseEndpointsNotServed
	}
	carrier, err := NewEndpointCarrier(agent, func(hub *DataCarrierLeaseHub) (*DataCarrierLeaseCarrier, error) {
		config := r.route
		config.Hub = hub
		return NewDataCarrierLeaseCarrier(config)
	})
	if err != nil {
		_ = r.release(ctx)
		return nil, err
	}
	carrier.attach = r.attachPrivate
	return &machineLeaseCarrier{inner: carrier, runtime: r}, nil
}

// ResolveLeaseCarrier attaches a server-delivered dispatch to this stable
// host runtime. The dispatch already contains the authoritative lease target
// and owner binding; this method only creates the lazy attachment carrier.
// Actual carrier allocation remains deferred until Session.Run so a duplicate
// or canceled dispatch cannot create a second server-side attachment.
func (r *MachineLeaseRuntime) ResolveLeaseCarrier(ctx context.Context, request DispatchRequest) (Carrier, error) {
	if r == nil || ctx == nil {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	if _, err := request.Validate(r.machineID, serverclock.Now().UTC()); err != nil {
		return nil, err
	}
	return r.NewCarrier(ctx, leaseTarget(request.Target), request.OwnerMachineID, request.OwnerSessionID)
}

// MachineAuthSource returns the same renewable source used by the attachment
// client. API callers can install it on api.Client for machine-proof temporary tunnel
// create/renew/stop calls without taking ownership of its secret material.
func (r *MachineLeaseRuntime) MachineAuthSource() (api.MachineAuthSource, error) {
	if r == nil {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrMachineLeaseRuntimeClosed
	}
	return r.auth, nil
}

// PrivateAccessSource returns the stable runtime's narrow PAC and CONNECT
// source. Callers do not receive the renewable machine credential or carrier
// ownership; every Open reauthorizes through this runtime.
func (r *MachineLeaseRuntime) PrivateAccessSource() (*PrivateAccessSource, error) {
	if r == nil {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.private == nil {
		return nil, ErrMachineLeaseRuntimeClosed
	}
	return r.private, nil
}

// Close fences route hubs and closes the source-owned authenticated carrier.
// It is safe to call after all route carriers have released themselves.
func (r *MachineLeaseRuntime) Close(ctx context.Context) error {
	if r == nil || ctx == nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	if r.private != nil {
		r.private.Close()
	}
	return r.sessions.Close(ctx)
}

func (r *MachineLeaseRuntime) release(ctx context.Context) error {
	r.mu.Lock()
	if r.refs > 0 {
		r.refs--
	}
	r.mu.Unlock()
	// The runtime is owned by stable hostd, not by an individual temporary tunnel
	// route. A route release only drops its reference; closing the shared
	// machine carrier here would make the next server dispatch fail. Hostd's
	// production assembly calls Close exactly once during shutdown.
	_ = ctx
	return nil
}

// leaseCarrier is a carrier that follows the session's current lease.
type leaseCarrier interface {
	Carrier
	RunWithLease(context.Context, func() Lease, LeaseMutation, func(Lease) error) error
}

type machineLeaseCarrier struct {
	inner   leaseCarrier
	runtime *MachineLeaseRuntime
	once    sync.Once
	mu      sync.Mutex
	err     error
}

func (c *machineLeaseCarrier) Run(ctx context.Context, lease Lease, ready func(Lease) error) error {
	if c == nil || c.inner == nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	return c.inner.Run(ctx, lease, ready)
}

func (c *machineLeaseCarrier) RunWithLease(ctx context.Context, currentLease func() Lease, mutate LeaseMutation, ready func(Lease) error) error {
	if c == nil || c.inner == nil || currentLease == nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	return c.inner.RunWithLease(ctx, currentLease, mutate, ready)
}

// MachineAuthSource exposes the same renewable source used by this carrier's
// attachment client. The CLI installs it on its API client before creating the
// lease, so the owner-session nonce can never become the machine identity.
func (c *machineLeaseCarrier) MachineAuthSource() (api.MachineAuthSource, error) {
	if c == nil || c.runtime == nil {
		return nil, ErrMachineLeaseRuntimeInvalid
	}
	return c.runtime.MachineAuthSource()
}

func (c *machineLeaseCarrier) Close(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrMachineLeaseRuntimeInvalid
	}
	c.once.Do(func() {
		c.err = errors.Join(c.inner.Close(ctx), c.runtime.release(ctx))
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

var _ Carrier = (*machineLeaseCarrier)(nil)
var _ api.MachineAuthSource = (*machinecontrol.Source)(nil)
