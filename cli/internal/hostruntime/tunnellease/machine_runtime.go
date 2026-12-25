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
)

var (
	ErrMachineLeaseRuntimeInvalid = errors.New("invalid machine tunnel runtime")
	ErrMachineLeaseRuntimeClosed  = errors.New("machine tunnel runtime is closed")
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

	// PrivateRoutesEvents ends the accessor snapshot reuse: a pushed route change refetches at once and,
	// while the event stream is healthy, an unchanged snapshot is not refetched every second.
	PrivateRoutesEvents *machineevents.Subscription
}

// MachineLeaseRuntime owns the machine's authenticated carrier source for reaching private tunnels, and its renewable identity.
type MachineLeaseRuntime struct {
	sessions *MachineAttachmentSessionSource
	private  *PrivateAccessSource
	auth     *machinecontrol.Source

	mu     sync.Mutex
	closed bool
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
	return &MachineLeaseRuntime{sessions: sessions, private: privateAccess, auth: auth}, nil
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

var _ api.MachineAuthSource = (*machinecontrol.Source)(nil)
