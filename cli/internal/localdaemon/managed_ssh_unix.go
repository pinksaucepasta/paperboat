//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

type ManagedSSHConfig struct {
	ServerURL            string
	Auth                 config.AuthSource
	Store                config.ProfileStore
	AccountID            string
	CLIClientSessionID   string
	Home                 string
	RuntimeDirectory     string
	Executable           string
	OwnerUID             uint32
	InheritedAgentSocket string
	// LANPrefixes returns the published subnets the account may reach (the machine-services snapshot); OpenSSH sends
	// raw addresses inside them to pb's proxy. Nil: none. Whoever holds the snapshot asks for an inventory refresh
	// when the list changes.
	LANPrefixes func() []netip.Prefix
}

type ManagedSSHRuntime struct {
	agent   *managedssh.AgentService
	mu      sync.Mutex
	refresh func(context.Context, []api.UserMachine) error
	// domain is the alias domain of the last installed OpenSSH configuration, guarded by mu after start.
	domain *string
}

// StartManagedSSH starts the agent and installs the OpenSSH configuration for
// machines, the inventory's list; it never lists machines itself.
func StartManagedSSH(ctx context.Context, cfg ManagedSSHConfig, machines []api.UserMachine) (*ManagedSSHRuntime, error) {
	if ctx == nil || strings.TrimSpace(cfg.ServerURL) == "" || cfg.Auth == nil || cfg.Store.Path == "" || strings.TrimSpace(cfg.CLIClientSessionID) == "" || strings.TrimSpace(cfg.AccountID) == "" || !filepath.IsAbs(cfg.Home) || !filepath.IsAbs(cfg.RuntimeDirectory) || !filepath.IsAbs(cfg.Executable) {
		return nil, ErrInvalidInventoryConfig
	}
	identity, err := cfg.Store.ManagedSSHIdentity(cfg.ServerURL, cfg.AccountID)
	if err != nil {
		return nil, err
	}
	credential, err := cfg.Auth.Credential()
	if err != nil {
		return nil, err
	}
	client := api.New(cfg.ServerURL, credential, nil)
	client.SetCredentialSource(cfg.Auth)
	capabilities, err := managedssh.ProbeOpenSSH(ctx, "ssh", 5*time.Second)
	if err != nil || !capabilities.Ready() {
		return nil, errors.Join(managedssh.ErrOpenSSHUnavailable, err)
	}
	agent, err := managedssh.StartAgentService(ctx, managedssh.AgentServiceConfig{RuntimeDirectory: cfg.RuntimeDirectory, InheritedAgentSocket: cfg.InheritedAgentSocket, Signer: identity.Signer, MaxConnections: 32, IdleTimeout: 2 * time.Minute, DelegateTimeout: 3 * time.Second})
	if err != nil {
		return nil, err
	}
	if err := managedssh.InstallManagedIdentityPublicKey(cfg.Home, cfg.OwnerUID, identity.PublicKey); err != nil {
		return nil, errors.Join(err, agent.Close())
	}
	if strings.ContainsAny(cfg.Executable, "'\"%") {
		return nil, errors.Join(ErrInvalidInventoryConfig, errors.New("the pb executable path holds a quote or % that OpenSSH configuration cannot carry"))
	}
	domain := new(string)
	clientConfiguration := cachedClientConfiguration(client.ClientConfiguration, func() time.Time { return clientConfigurationNow() })
	install := func(refreshCtx context.Context, machines []api.UserMachine) error {
		// The alias domain comes from discovery and may change: read at most every clientConfigurationTTL.
		configuration, err := clientConfiguration(refreshCtx)
		if err != nil {
			return err
		}
		knownHosts := filepath.Join(cfg.RuntimeDirectory, "ssh_known_hosts")
		if err := atomicfile.Write(knownHosts, managedSSHKnownHosts(machines, configuration.LocalAccessBaseDomain), atomicfile.CurrentOwnerOptions(0o600)); err != nil {
			return fmt.Errorf("write managed SSH known hosts: %w", err)
		}
		_, err = managedssh.InstallOpenSSHConfig(managedssh.OpenSSHConfig{
			Home: cfg.Home, OwnerUID: cfg.OwnerUID, AliasDomain: configuration.LocalAccessBaseDomain,
			ProxyCommand:      ManagedSSHProxyCommandFor(cfg.Executable),
			KnownHostsCommand: "/bin/cat " + strconv.Quote(knownHosts),
			AgentSocket:       agent.Socket(),
			IdentityFile:      managedssh.ManagedIdentityPublicKeyPath(cfg.Home),
			// Match exec runs through the user's shell: single quotes keep the path one word.
			CertificateCommand: "'" + cfg.Executable + "'",
			Targets:            managedSSHAliasTargets(machines),
			LANPrefixes:        managedSSHLANPrefixes(cfg.LANPrefixes),
		})
		if err == nil {
			*domain = configuration.LocalAccessBaseDomain
		}
		return err
	}
	// ctx is the daemon's lifetime: the agent above serves on it. The first configuration install
	// asks the server, so it gets its own bound.
	installCtx, cancelInstall := context.WithTimeout(ctx, managedSSHInstallTimeout)
	err = install(installCtx, machines)
	cancelInstall()
	if err != nil {
		return nil, errors.Join(err, agent.Close())
	}
	return &ManagedSSHRuntime{agent: agent, refresh: renewingManagedSSHInstall(install, client, cfg.Home, identity.PublicKey, cfg.CLIClientSessionID), domain: domain}, nil
}

// ManagedSSHProxyCommandFor is the fragment's ProxyCommand for executable, quoted for OpenSSH here.
func ManagedSSHProxyCommandFor(executable string) string {
	return managedSSHProxyCommand(strconv.Quote(executable))
}

// Refresh rewrites the managed aliases for machines, the inventory's latest list.
func (r *ManagedSSHRuntime) Refresh(ctx context.Context, machines []api.UserMachine) error {
	if r == nil || r.refresh == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refresh(ctx, machines)
}

// Domain is the alias domain the managed OpenSSH configuration uses, for the CLI's SSH helpers.
func (r *ManagedSSHRuntime) Domain() string {
	if r == nil || r.domain == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.domain
}

func (r *ManagedSSHRuntime) Close() error {
	if r == nil || r.agent == nil {
		return nil
	}
	return r.agent.Close()
}

func ManagedSSHHealthCode(err error) string {
	return managedSSHHealthCode(err)
}
