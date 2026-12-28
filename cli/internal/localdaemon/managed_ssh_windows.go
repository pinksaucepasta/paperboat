//go:build windows

package localdaemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/windows"
)

const (
	windowsManagedSSHMaxConfig = 1 << 20
)

type ManagedSSHRuntime struct {
	closeFn func() error
	refresh func(context.Context, []api.UserMachine) error
	// names are the endings of the last installed OpenSSH configuration, guarded by mu after start.
	names *sshnames.Endings
	mu    sync.Mutex
	once  sync.Once
	err   error
}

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
	capabilities, err := managedssh.ProbeOpenSSH(ctx, "ssh.exe", 5*time.Second)
	if err != nil || !capabilities.Ready() {
		return nil, errors.Join(managedssh.ErrOpenSSHUnavailable, err)
	}
	agentRuntime, err := startWindowsAgent(ctx, identity.Signer, cfg.InheritedAgentSocket)
	if err != nil {
		return nil, err
	}
	installed := new(sshnames.Endings)
	clientConfiguration := cachedClientConfiguration(client.ClientConfiguration, func() time.Time { return clientConfigurationNow() })
	install := func(refreshCtx context.Context, machines []api.UserMachine) error {
		// The endings come from discovery and may change: read at most every clientConfigurationTTL.
		names, err := cfg.names(refreshCtx, clientConfiguration, machines)
		if err != nil {
			return err
		}
		result, err := installWindowsOpenSSHConfig(cfg, agentRuntime.socket, identity.PublicKey, names, managedSSHAliasTargets(machines), cfg.shortHosts(machines))
		if err != nil {
			return err
		}
		*installed = result.Endings
		return nil
	}
	// ctx is the daemon's lifetime: the agent above serves on it. The first configuration install
	// asks the server, so it gets its own bound.
	installCtx, cancelInstall := context.WithTimeout(ctx, managedSSHInstallTimeout)
	err = install(installCtx, machines)
	cancelInstall()
	if err != nil {
		return nil, errors.Join(err, agentRuntime.Close())
	}
	return &ManagedSSHRuntime{closeFn: agentRuntime.Close, refresh: renewingManagedSSHInstall(install, client, cfg.Home, identity.PublicKey, cfg.CLIClientSessionID), names: installed}, nil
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

// Names are the endings the managed OpenSSH configuration answers, for the CLI's SSH helpers.
func (r *ManagedSSHRuntime) Names() sshnames.Endings {
	if r == nil || r.names == nil {
		return sshnames.Endings{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.names
}

func (r *ManagedSSHRuntime) Close() error {
	if r == nil || r.closeFn == nil {
		return nil
	}
	r.once.Do(func() { r.err = r.closeFn() })
	return r.err
}

func ManagedSSHHealthCode(err error) string {
	return managedSSHHealthCode(err)
}

type windowsAgentRuntime struct {
	socket   string
	cancel   context.CancelFunc
	done     chan error
	delegate net.Conn
	once     sync.Once
	err      error
}

func startWindowsAgent(parent context.Context, signer ssh.Signer, inherited string) (*windowsAgentRuntime, error) {
	if parent == nil || signer == nil {
		return nil, managedssh.ErrAgentDenied
	}
	ownerSID, err := currentWindowsUserSID()
	if err != nil {
		return nil, err
	}
	pipe, err := managedssh.InstalledAgentSocket("")
	if err != nil {
		return nil, err
	}
	listener, err := winio.ListenPipe(pipe, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + ownerSID + ")",
		MessageMode:        false,
		InputBufferSize:    managedssh.MaxAgentRequestBytes + 4,
		OutputBufferSize:   managedssh.MaxAgentRequestBytes + 4,
	})
	if err != nil {
		return nil, err
	}
	managed, err := managedssh.NewAgent(signer)
	if err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	var delegate agent.ExtendedAgent
	var delegateConnection net.Conn
	if inherited != "" {
		if !validWindowsAgentPipe(inherited) || strings.EqualFold(inherited, pipe) {
			return nil, errors.Join(managedssh.ErrAgentDenied, listener.Close())
		}
		delegateConnection, err = winio.DialPipeContext(parent, inherited)
		if err != nil {
			return nil, errors.Join(err, listener.Close())
		}
		delegate = agent.NewClient(delegateConnection)
	}
	aggregate, err := managedssh.NewAggregate(managed, delegate)
	if err != nil {
		cleanupErr := listener.Close()
		if delegateConnection != nil {
			cleanupErr = errors.Join(cleanupErr, delegateConnection.Close())
		}
		return nil, errors.Join(err, cleanupErr)
	}
	runCtx, cancel := context.WithCancel(parent)
	runtime := &windowsAgentRuntime{socket: pipe, cancel: cancel, done: make(chan error, 1), delegate: delegateConnection}
	go func() {
		defer safego.Report()
		runtime.done <- (managedssh.Server{Agent: aggregate, MaxConnections: 32, IdleTimeout: 2 * time.Minute}).Serve(runCtx, listener)
	}()
	return runtime, nil
}

func (r *windowsAgentRuntime) Close() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		r.cancel()
		r.err = <-r.done
		if r.delegate != nil {
			r.err = errors.Join(r.err, r.delegate.Close())
		}
	})
	return r.err
}

func validWindowsAgentPipe(value string) bool {
	const prefix = "\\\\.\\pipe\\"
	return strings.HasPrefix(strings.ToLower(value), prefix) && len(value) > len(prefix) && len(value) <= 256 && !strings.ContainsAny(value[len(prefix):], "/\\\\:*?\"<>|"+"\x00\r\n")
}

func installWindowsOpenSSHConfig(cfg ManagedSSHConfig, agentSocket, publicKey string, names sshnames.Endings, targets []managedssh.OpenSSHAliasTarget, shortHosts []string) (managedssh.OpenSSHConfigResult, error) {
	if err := managedssh.InstallManagedIdentityPublicKey(cfg.Home, cfg.OwnerUID, publicKey); err != nil {
		return managedssh.OpenSSHConfigResult{}, err
	}
	identityFile := managedssh.ManagedIdentityPublicKeyPath(cfg.Home)
	executable := quoteWindowsOpenSSH(windowsOpenSSHExecutable(cfg.Executable))
	// Match exec takes one quoted word, so the path there has no spaces: its 8.3 short form, slashed but without the
	// `//?/` prefix the ProxyCommand needs: the built-in OpenSSH cannot start a Match exec command by that name (the
	// Match never applied and `ssh -G` hung on a Windows test VM, 2026-11-16).
	short, err := windowsShortPath(cfg.Executable)
	if err != nil {
		return managedssh.OpenSSHConfigResult{}, err
	}
	return managedssh.InstallOpenSSHConfig(managedssh.OpenSSHConfig{
		Home: cfg.Home, OwnerUID: cfg.OwnerUID, Endings: names,
		ProxyCommand:         ManagedSSHProxyCommandFor(cfg.Executable),
		KnownHostsCommand:    executable + " __ssh-known-hosts --host %h --port %p",
		LANKnownHostsCommand: lanKnownHostsCommand(executable),
		AgentSocket:          agentSocket,
		IdentityFile:         identityFile,
		CertificateCommand:   strings.ReplaceAll(short, `\`, "/"),
		Targets:              targets,
		ShortHosts:           shortHosts,
	})
}

// ManagedSSHProxyCommandFor is the fragment's ProxyCommand for executable, in the form both Windows ssh flavours run.
func ManagedSSHProxyCommandFor(executable string) string {
	return managedSSHProxyCommand(quoteWindowsOpenSSH(windowsOpenSSHExecutable(executable)))
}

func windowsShortPath(path string) (string, error) {
	long, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(long, &buffer[0], uint32(len(buffer)))
	if err != nil || n == 0 || int(n) >= len(buffer) {
		return "", fmt.Errorf("find the short path of %s for the SSH configuration: %w", path, err)
	}
	short := windows.UTF16ToString(buffer[:n])
	if strings.ContainsAny(short, " \"%") {
		return "", fmt.Errorf("the short path of %s still has a space; enable 8.3 names on its drive or install pb in a path without spaces", path)
	}
	return short, nil
}

func quoteWindowsOpenSSH(value string) string {
	return "\"" + strings.ReplaceAll(value, "\"", "\\\"") + "\""
}
