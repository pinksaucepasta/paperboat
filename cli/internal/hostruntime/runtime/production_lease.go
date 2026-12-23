//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

// productionLeaseAssembly owns the single tunnel carrier runtime used by
// stable hostd. The dispatch manager, owner registry, and carrier provider
// share this object so independent server dispatches cannot create competing
// carriers for the same machine identity.
type productionLeaseAssembly struct {
	runtime       *tunnellease.MachineLeaseRuntime
	dispatcher    *tunnellease.DispatchManager
	owners        *tunnellease.RuntimeOwnerSessionRegistry
	ownerLeases   *tunnellease.OwnerSessionLeaseManager
	privateAccess *privatetunnelproxy.AccessService
	privateTCP    *tunnellease.PrivateTCPAccessManager
	cancel        context.CancelFunc
	runCtx        context.Context
	runtimeDone   chan struct{}
	once          sync.Once
	createTunnel  server.TunnelCreator
}

type productionLeaseAssemblyConfig struct {
	ControlURL             string
	StateRoot              string
	MachineID              string
	InstallationGeneration int64
	BootID                 string
	// OSBootID identifies this boot of the machine; background temporary tunnels are resumed only within it.
	OSBootID          string
	LocalControlToken string
	Transport         http.RoundTripper
	RunContext        context.Context
	Carrier           connector.DataCarrierPoolConfig
	OriginDial        tunnellease.LeaseOriginDialer
	PrivatePAC        privatetunnelproxy.PACConfigurator
	// InspectorStore and InspectorRegistry thread the daemon's one shared
	// inspector capture store and replay bindings into ephemeral carriers.
	// Nil disables ephemeral HTTP capture/replay.
	InspectorStore    *inspector.Store
	InspectorRegistry *inspector.Registry
	InspectorHTTP     tunnelmanager.AuthenticatedInspectorHTTP
	InboxPath         func() (string, error)
	// PrivateRoutesEvents wakes when the machine's private routes change (nil: poll only).
	PrivateRoutesEvents *machineevents.Subscription
	// LeasesChanged wakes when one of the machine's temporary tunnels changed on the server (nil: next renewal).
	LeasesChanged <-chan struct{}
}

func newProductionLeaseAssembly(config productionLeaseAssemblyConfig) (*productionLeaseAssembly, error) {
	if config.RunContext == nil {
		return nil, errors.Join(ErrProductionInvalid, tunnellease.ErrMachineLeaseRuntimeInvalid)
	}
	runtime, err := tunnellease.NewMachineLeaseRuntime(tunnellease.MachineLeaseRuntimeConfig{
		ControlURL:          config.ControlURL,
		StateRoot:           config.StateRoot,
		RunContext:          config.RunContext,
		Transport:           config.Transport,
		Carrier:             config.Carrier,
		OriginDial:          config.OriginDial,
		Inspector:           config.InspectorStore,
		Registry:            config.InspectorRegistry,
		InspectorHTTP:       config.InspectorHTTP,
		InboxPath:           config.InboxPath,
		PrivateRoutesEvents: config.PrivateRoutesEvents,
		ObserveStreamError: func(err error) {
			if err != nil {
				logLeaseStreamError(err)
				errorreport.Current().CaptureFailure(config.RunContext, "paperboat-daemon", "tunnel", "delivery", "transport_failed", err)
			}
		},
	})
	if err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	privateSource, err := runtime.PrivateAccessSource()
	if err != nil {
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	privatePAC, addressFile := config.PrivatePAC, ""
	if privatePAC == nil {
		addressFile = privatetunnelproxy.AddressPath(config.StateRoot)
		if err := os.MkdirAll(filepath.Join(config.StateRoot, "private-access"), 0o700); err != nil {
			_ = runtime.Close(context.WithoutCancel(config.RunContext))
			return nil, errors.Join(ErrProductionInvalid, err)
		}
		privatePAC, err = newPlatformPrivatePAC(config.StateRoot)
		if err != nil {
			_ = runtime.Close(context.WithoutCancel(config.RunContext))
			return nil, errors.Join(ErrProductionInvalid, err)
		}
	}
	privateService, err := privatetunnelproxy.NewAccessService(privatetunnelproxy.AccessServiceConfig{
		Proxy:        privatetunnelproxy.AccessProxyConfig{Source: privateSource, LAN: daemonLANSource(), AddressFile: addressFile},
		Configurator: privatePAC, NoDesktop: privateproxyconfig.NothingToSet,
	})
	if err != nil {
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	authSource, err := runtime.MachineAuthSource()
	if err != nil {
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	apiClient := clientapi.New(config.ControlURL, clientconfig.Credential{}, &http.Client{Transport: config.Transport, Timeout: 15 * time.Second})
	apiClient.SetMachineAuth(authSource)
	leases, err := tunnellease.NewAPILeaseClient(apiClient)
	if err != nil {
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	readiness, err := tunnellease.NewHTTPDispatchReadinessObserver(tunnellease.HTTPDispatchReadinessObserverConfig{
		ControlURL:   config.ControlURL,
		AllowedHosts: []string{controlHostname(config.ControlURL)},
		Identities:   authSource,
		Proofs:       authSource,
		Transport:    config.Transport,
	})
	if err != nil {
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	ctx, cancel := context.WithCancel(config.RunContext)
	if config.InspectorStore != nil {
		config.InspectorStore.SaveWhile(func() bool { return config.RunContext.Err() == nil && ctx.Err() == nil })
	}
	runtimeDone := make(chan struct{})
	owners, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{
		MachineID: config.MachineID, RuntimeDone: runtimeDone,
	})
	if err != nil {
		cancel()
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	ownerLeases, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{
		MachineID: config.MachineID, ControlToken: config.LocalControlToken, Registry: owners,
		RunContext: ctx, HandoverDir: filepath.Join(config.StateRoot, "tunnel", "foreground-leases"),
	})
	if err != nil {
		_ = owners.Shutdown(context.WithoutCancel(config.RunContext))
		cancel()
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	background := &tunnellease.BackgroundResume{
		Store:        tunnellease.NewBackgroundStore(filepath.Join(config.StateRoot, "tunnel", "background-tunnels.json")),
		OSBootID:     config.OSBootID,
		IsBackground: ownerLeases.IsBackground,
		Current:      readiness.CurrentLease,
	}
	if store := config.InspectorStore; store != nil {
		// A temporary tunnel deleted just before a restart never runs again to end its capture setting itself.
		background.Dropped = func(tunnelID string) {
			if err := store.Forget(tunnelv1.DefaultRouteID(tunnelID)); err != nil {
				slog.Warn("inspector policy file was not rewritten for a temporary tunnel that will not resume", "tunnel", tunnelID, "error", err)
			}
		}
	}
	dispatcher, err := tunnellease.NewDispatchManager(tunnellease.DispatchManagerConfig{
		MachineID:              config.MachineID,
		InstallationGeneration: config.InstallationGeneration,
		BootID:                 config.BootID,
		Leases:                 leases,
		Carriers:               runtime,
		Readiness:              readiness,
		Owners:                 owners,
		RunContext:             ctx,
		Background:             background,
		Changed:                config.LeasesChanged,
	})
	if err != nil {
		_ = ownerLeases.Close()
		_ = owners.Shutdown(context.WithoutCancel(config.RunContext))
		cancel()
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	privateTCP, err := tunnellease.NewPrivateTCPAccessManager(tunnellease.PrivateTCPAccessManagerConfig{Runtime: runtime, ControlToken: config.LocalControlToken, RunContext: ctx})
	if err != nil {
		_ = dispatcher.Shutdown(context.WithoutCancel(config.RunContext))
		_ = ownerLeases.Close()
		_ = owners.Shutdown(context.WithoutCancel(config.RunContext))
		cancel()
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	return &productionLeaseAssembly{runtime: runtime, dispatcher: dispatcher, owners: owners, ownerLeases: ownerLeases, privateAccess: privateService, privateTCP: privateTCP, cancel: cancel, runCtx: ctx, runtimeDone: runtimeDone, createTunnel: apiClient.CreateTunnelV1}, nil
}

// daemonLANSource is the local daemon's LAN route table (published LAN services, subnets, exit node), which the
// same PAC + proxy routes: the daemon holds the sign-in their grants are issued under. Without a daemon address
// the proxy serves temporary tunnels only.
func daemonLANSource() privatetunnelproxy.LANSource {
	paths, err := localapi.CurrentPaths(daemonPushUID())
	if err == nil {
		var client *localapi.Client
		if client, err = localapi.NewClient(paths.SocketPath, 5*time.Second); err == nil {
			return client
		}
	}
	slog.Warn("LAN routes are off in the private access proxy: the local daemon's address is unknown", "error", err)
	return nil
}

func controlHostname(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func (a *productionLeaseAssembly) Dispatch(ctx context.Context, authorization tunnellease.DispatchAuthorization, request tunnellease.DispatchRequest) (tunnellease.DispatchOutcome, error) {
	if a == nil || a.dispatcher == nil {
		return tunnellease.DispatchOutcome{}, tunnellease.ErrDispatchUnavailable
	}
	return a.dispatcher.Dispatch(ctx, authorization, request)
}

func (a *productionLeaseAssembly) Start(ctx context.Context) error {
	if a == nil || a.privateAccess == nil || ctx == nil {
		return ErrProductionInvalid
	}
	// Resuming background temporary tunnels waits for the control plane, so it must not hold up the start.
	go a.dispatcher.RestoreBackground(a.runCtx)
	return startLeasePrivateAccess(ctx, a.privateAccess)
}

type leasePrivateAccessLifecycle interface {
	Start(context.Context) error
}

// The private-tunnel PAC belongs to an interactive desktop session. A
// headless Linux host cannot install one, but it can still serve public
// temporary tunnels. Only a proven unavailable desktop capability is optional;
// operational or cleanup failures must reach the runtime lifecycle owner.
func startLeasePrivateAccess(ctx context.Context, service leasePrivateAccessLifecycle) error {
	if service == nil || ctx == nil {
		return ErrProductionInvalid
	}
	err := service.Start(ctx)
	if privateproxyconfig.NothingToSet(err) {
		return nil
	}
	// A user registry that cannot be read or written must not take temporary tunnels and owner sessions down on Windows.
	var configurator *privatetunnelproxy.ConfiguratorError
	if goruntime.GOOS == "windows" && errors.As(err, &configurator) {
		slog.Warn("the browser proxy setting of this user could not be made", "error", err)
		return nil
	}
	return err
}

// StopAccepting hands the browser proxy to the next generation (Host.DrainLocal).
func (a *productionLeaseAssembly) StopAccepting(ctx context.Context) error {
	if a == nil || a.privateAccess == nil {
		return nil
	}
	return a.privateAccess.StopAccepting(ctx)
}

func (a *productionLeaseAssembly) Shutdown(ctx context.Context) error {
	if a == nil || ctx == nil {
		return ErrProductionInvalid
	}
	var result error
	a.once.Do(func() {
		if a.privateTCP != nil {
			result = errors.Join(result, a.privateTCP.Close())
		}
		if a.privateAccess != nil {
			result = errors.Join(result, a.privateAccess.Shutdown(ctx))
		}
		if a.cancel != nil {
			a.cancel()
		}
		if a.dispatcher != nil {
			result = errors.Join(result, a.dispatcher.Shutdown(ctx))
		}
		if a.ownerLeases != nil {
			result = errors.Join(result, a.ownerLeases.Close())
		}
		if a.owners != nil {
			result = errors.Join(result, a.owners.Shutdown(ctx))
		}
		if a.runtime != nil {
			result = errors.Join(result, a.runtime.Close(ctx))
		}
		if a.runtimeDone != nil {
			close(a.runtimeDone)
		}
	})
	return result
}

func (a *productionLeaseAssembly) PrivateTCPAccess() http.Handler {
	if a == nil {
		return nil
	}
	return a.privateTCP
}

func (a *productionLeaseAssembly) OwnerSessionLeases() *tunnellease.OwnerSessionLeaseManager {
	if a == nil {
		return nil
	}
	return a.ownerLeases
}

var _ interface {
	Dispatch(context.Context, tunnellease.DispatchAuthorization, tunnellease.DispatchRequest) (tunnellease.DispatchOutcome, error)
	Start(context.Context) error
	Shutdown(context.Context) error
} = (*productionLeaseAssembly)(nil)

// leaseStreamLog bounds the local log of tunnel streams the device closed with an error: one line per
// leaseStreamLogEvery, with the count it held back, so a refused stream is never a silent EOF at the edge.
var leaseStreamLog struct {
	sync.Mutex
	last       time.Time
	suppressed int
}

const leaseStreamLogEvery = 30 * time.Second

func logLeaseStreamError(err error) {
	leaseStreamLog.Lock()
	now := time.Now()
	if !leaseStreamLog.last.IsZero() && now.Sub(leaseStreamLog.last) < leaseStreamLogEvery {
		leaseStreamLog.suppressed++
		leaseStreamLog.Unlock()
		return
	}
	suppressed := leaseStreamLog.suppressed
	leaseStreamLog.last, leaseStreamLog.suppressed = now, 0
	leaseStreamLog.Unlock()
	slog.Warn("tunnel stream closed with an error", "error", err, "suppressed", suppressed)
}
