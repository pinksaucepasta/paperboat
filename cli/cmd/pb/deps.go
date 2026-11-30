package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

func backendClient(c *command.Context) (*api.Client, error) {
	d, err := buildDeps(c)
	if err != nil {
		return nil, err
	}
	if d.cfg.ServerURL == "" {
		return nil, commandRejection{reason: commandRejectMissingServer}
	}
	client, err := newWorkspaceAPIClient(c, d.cfg.ServerURL, d.auth)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// deps bundles production dependencies for a command.
type deps struct {
	cfg              *config.Config
	auth             config.AuthSource
	resolver         resolver.MachineResolver
	tunnel           tunnel.Tunnel
	peerLocal        *localapi.Client
	peerApplications peerApplicationTunnel
	telemetry        telemetry.Sink
}

type peerApplicationTunnel interface {
	Dial(context.Context, resolver.ConnectInfo) (tunnel.Conn, error)
	DialExec(context.Context, resolver.ConnectInfo, tunnel.ExecRequest) (tunnel.ExecConn, error)
	DialSSH(context.Context, resolver.ConnectInfo, string) (tunnel.Conn, error)
}

func buildDeps(c *command.Context) (*deps, error) {
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return nil, err
	}
	if s := c.String("server"); s != "" {
		normalized, err := config.NormalizeServerURL(s)
		if err != nil {
			return nil, err
		}
		cfg.ServerURL = normalized
	} else if cfg.ServerURL != "" {
		normalized, err := config.NormalizeServerURL(cfg.ServerURL)
		if err != nil {
			return nil, fmt.Errorf("invalid configured Paperboat server: %w", err)
		}
		cfg.ServerURL = normalized
	}
	var authSource config.AuthSource = config.NoCredentialsSource{}
	if cfg.ServerURL != "" {
		authSource, err = sessionauth.NewSource(cfg)
		if err != nil {
			return nil, err
		}
	}
	var selectedTunnel tunnel.Tunnel
	var peerApplications peerApplicationTunnel
	var peerLocal *localapi.Client
	if cfg.ServerURL != "" {
		paths, pathsErr := hostDependenciesOf(c.Context).daemonPaths()
		if pathsErr != nil {
			return nil, pathsErr
		}
		localClient, clientErr := localapi.NewClient(paths.SocketPath, time.Duration(config.PeerConnectTimeoutMilliseconds)*time.Millisecond)
		if clientErr != nil {
			return nil, clientErr
		}
		localPeer := &tunnel.LocalPeerTunnel{Client: localClient}
		peerApplications = localPeer
		peerLocal = localClient
		selectedTunnel = localPeer
	}
	return &deps{
		cfg:              cfg,
		auth:             authSource,
		resolver:         nil,
		tunnel:           selectedTunnel,
		peerLocal:        peerLocal,
		peerApplications: peerApplications,
	}, nil
}

func runtimeIdentityStore() (*identity.Store, error) {
	stateRoot, foreground, err := runtimeStateRoot()
	if err != nil {
		return nil, err
	}
	return identity.Open(identity.Config{StateRoot: stateRoot, KeepRootOwner: foreground})
}

// foregroundRuntimeRoot and runtimeEUID are variables so tests choose the container layout and the caller.
var (
	foregroundRuntimeRoot = hostruntimecmd.ForegroundRuntimeRoot
	runtimeEUID           = os.Geteuid
)

// runtimeStateRoot is PAPERBOAT_RUNTIME_STATE_ROOT, else the user's state root. Root, or the runtime user, in a
// container whose machine was enrolled by pb daemon --foreground has no registration of its own: it uses the foreground daemon's state
// (foreground true), whose files must stay owned by the runtime user.
func runtimeStateRoot() (root string, foreground bool, err error) {
	if root := os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT"); root != "" {
		return root, false, nil
	}
	root, err = helperconfig.DefaultStateRoot(os.Getenv)
	if err != nil {
		return "", false, err
	}
	shared := foregroundRuntimeRoot()
	if shared == "" || regularFileExists(filepath.Join(root, "machine-registration.json")) ||
		!regularFileExists(filepath.Join(shared, "machine-registration.json")) {
		return root, false, nil
	}
	// Root, or the runtime user that owns the foreground state (docker exec -u paperboat): never another uid.
	if euid := runtimeEUID(); euid != 0 {
		if !ownedByUID(shared, euid) {
			return root, false, nil
		}
		// The runtime user's own daemon (started detached by pb login, no systemd) inherits this through the
		// service environment (localdaemon currentUserServiceConfig), so it reads the same registration.
		if err := os.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", shared); err != nil {
			return "", false, err
		}
	}
	return shared, true, nil
}

func regularFileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func configuredMachineID() (string, error) {
	store, err := runtimeIdentityStore()
	if err != nil {
		return "", err
	}
	registration, err := store.Registration()
	if errors.Is(err, os.ErrNotExist) {
		return "", commandPreparationFailure{step: prepareMachineNotAdded, cause: err}
	}
	if err != nil || registration.MachineID == "" {
		return "", commandPreparationFailure{step: prepareMachineRegistration, cause: err}
	}
	return registration.MachineID, nil
}
