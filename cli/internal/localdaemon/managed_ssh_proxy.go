package localdaemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// managedSSHNames are the endings the server publishes, checked: they decide which names get the managed key and host
// trust, so an unsafe list installs nothing.
func managedSSHNames(ctx context.Context, configuration func(context.Context) (clientapi.ClientConfiguration, error)) (sshnames.Endings, error) {
	value, err := configuration(ctx)
	if err != nil {
		return sshnames.Endings{}, err
	}
	names, err := sshnames.New(value.LocalAccessBaseDomain, value.SSHEndings)
	if err != nil {
		return sshnames.Endings{}, fmt.Errorf("the server's managed SSH names: %w", err)
	}
	return names, nil
}

// names are managedSSHNames and the workspace's own domain, for the machines that answer under it.
func (cfg ManagedSSHConfig) names(ctx context.Context, configuration func(context.Context) (clientapi.ClientConfiguration, error), machines []api.UserMachine) (sshnames.Endings, error) {
	names, err := managedSSHNames(ctx, configuration)
	if err != nil || cfg.OwnNames == nil {
		return names, err
	}
	return names.WithOwn(cfg.OwnNames(ctx, machines)), nil
}

// lanKnownHostsCommand carries a LAN host's accepted key over to the machine's other endings.
func lanKnownHostsCommand(quotedExecutable string) string {
	return quotedExecutable + " __ssh-known-hosts --host %h --port %p --key %K"
}

// managedSSHProxyCommand preserves the OS username through OpenSSH's shell.
func managedSSHProxyCommand(quotedExecutable string) string {
	return quotedExecutable + " __ssh-proxy --host %h --port %p --user \"%r\""
}

// windowsOpenSSHExecutable writes a drive-letter executable path in the one form both ssh flavours on Windows accept
// in the same ~/.ssh config, ProxyCommand and KnownHostsCommand alike. The built-in Microsoft OpenSSH takes any
// drive path; Git for Windows' MSYS ssh refuses C:\ and C:/ for KnownHostsCommand ("path is not absolute") and
// runs a ProxyCommand starting with a drive path through cmd.exe, which mis-parses it. `//?/C:/…` passed every
// check and ran in both (a Windows test VM, OpenSSH_for_Windows_10.0p2 and MSYS OpenSSH_10.6p1, 2026-11-12). A path that is
// not a drive path is only slashed.
func windowsOpenSSHExecutable(path string) string {
	slashed := strings.ReplaceAll(path, `\`, "/")
	if len(slashed) >= 3 && slashed[1] == ':' && slashed[2] == '/' && (slashed[0] >= 'A' && slashed[0] <= 'Z' || slashed[0] >= 'a' && slashed[0] <= 'z') {
		return "//?/" + slashed
	}
	return slashed
}
