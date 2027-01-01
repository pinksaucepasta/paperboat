//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

// productionLeaseAssembly is what the daemon needs for temporary tunnels and private access: the owner sessions of local
// commands, the keeper of the tunnels they hold open, and the machine's access to private tunnels.
type productionLeaseAssembly struct {
	runtime       *tunnellease.MachineLeaseRuntime
	keeper        *tunnellease.Keeper
	owners        *tunnellease.RuntimeOwnerSessionRegistry
	ownerLeases   *tunnellease.OwnerSessionLeaseManager
	privateAccess *privatetunnelproxy.AccessService
	privateTCP    *tunnellease.PrivateTCPAccessManager
	cancel        context.CancelFunc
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
	PrivatePAC        privatetunnelproxy.PACConfigurator
	// InspectorStore and InspectorRegistry hold what was captured; a temporary tunnel's ends with it. Nil: no capture.
	InspectorStore    *inspector.Store
	InspectorRegistry *inspector.Registry
	// PrivateRoutesEvents wakes when the machine's private routes change (nil: poll only).
	PrivateRoutesEvents *machineevents.Subscription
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
		PrivateRoutesEvents: config.PrivateRoutesEvents,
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
		Proxy:        privatetunnelproxy.AccessProxyConfig{Source: privateSource, LAN: daemonLANSource(), AddressFile: addressFile, Switch: switchToExit},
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
	keeper, err := tunnellease.NewKeeper(tunnellease.KeeperConfig{
		MachineID: config.MachineID, InstallationGeneration: config.InstallationGeneration, BootID: config.BootID, OSBootID: config.OSBootID,
		Leases: leases, Owners: owners, RunContext: ctx, IsBackground: ownerLeases.IsBackground,
		Store: tunnellease.NewBackgroundStore(filepath.Join(config.StateRoot, "tunnel", "background-tunnels.json")),
		Dropped: func(tunnelID string) {
			route := tunnelv1.DefaultRouteID(tunnelID)
			if config.InspectorRegistry != nil {
				config.InspectorRegistry.Unregister(route)
			}
			if config.InspectorStore != nil {
				if err := config.InspectorStore.Forget(route); err != nil {
					slog.Warn("inspector policy file was not rewritten for a temporary tunnel that ended", "tunnel", tunnelID, "error", err)
				}
			}
		},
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
		_ = keeper.Shutdown(context.WithoutCancel(config.RunContext))
		_ = ownerLeases.Close()
		_ = owners.Shutdown(context.WithoutCancel(config.RunContext))
		cancel()
		_ = runtime.Close(context.WithoutCancel(config.RunContext))
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	return &productionLeaseAssembly{runtime: runtime, keeper: keeper, owners: owners, ownerLeases: ownerLeases, privateAccess: privateService, privateTCP: privateTCP, cancel: cancel, runtimeDone: runtimeDone, createTunnel: createTunnelFor(apiClient)}, nil
}

// createTunnelFor creates a tunnel the person asked this machine for, in the workspace the request names: the machine's own client
// is bound to none, and a client refuses a request for a workspace that is not its own.
func createTunnelFor(client *clientapi.Client) server.TunnelCreator {
	return func(ctx context.Context, in clientapi.TunnelCreateInput, key, askedBy string) (clientapi.TunnelMutation, error) {
		bound, err := client.ForWorkspace(in.Workspace)
		if err != nil {
			return clientapi.TunnelMutation{}, err
		}
		return bound.CreateTunnelAskedV1(ctx, in, key, askedBy)
	}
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

func (a *productionLeaseAssembly) Start(ctx context.Context) error {
	if a == nil || a.privateAccess == nil || ctx == nil {
		return ErrProductionInvalid
	}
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
		if a.keeper != nil {
			result = errors.Join(result, a.keeper.Shutdown(ctx))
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
	Start(context.Context) error
	Shutdown(context.Context) error
} = (*productionLeaseAssembly)(nil)
