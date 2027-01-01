package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"github.com/spf13/cobra"
)

// SSH to published LAN hosts: the managed OpenSSH fragment sends `<service>.<machine>.<ending>` and, for a host of a
// published subnet, `192.168.1.50.<machine>.<ending>` to `pb __ssh-proxy`, which asks the daemon's LAN route table for
// one authorized stream to host:port (any port: the grant's policy check decides) and copies OpenSSH's bytes over it.

// lanSSHOpen opens one authorized stream to host:port through the daemon's route table (localapi.Client.OpenLAN).
type lanSSHOpen func(ctx context.Context, host string, port uint16) (net.Conn, error)

// proxyLANSSH is `pb __ssh-proxy` for a published LAN host.
func proxyLANSSH(cobraCommand *cobra.Command, ctx *command.Context, host, portText string) error {
	d, err := buildDeps(ctx)
	if err != nil {
		return err
	}
	if d.peerLocal == nil {
		return errors.New("Paperboat server is required for SSH")
	}
	return lanSSHProxy(cobraCommand, d.peerLocal.OpenLAN, host, portText)
}

// proxyShortLANSSH is `pb __ssh-proxy --service`: OpenSSH applied the rules of a LAN host named <service>.<ending>, so
// only such a host is opened. A machine that took the name since is not a route here and is refused.
func proxyShortLANSSH(cobraCommand *cobra.Command, ctx *command.Context, host, portText string) error {
	names, err := configuredManagedSSHNames(ctx)
	if err != nil {
		return friendlyCommandError(err)
	}
	name, err := managedssh.ParseShortServiceHost(host, names)
	if err != nil {
		return err
	}
	return proxyLANSSH(cobraCommand, ctx, name+"."+names.Canonical(), portText)
}

// shortLANHost is name as a published LAN host's full name when this computer reaches one as <name>.<domain>. Those names are
// never a machine's.
func shortLANHost(ctx context.Context, name string, names func() sshnames.Endings) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	routes, err := daemonLANRoutes(ctx)
	name = strings.ToLower(name)
	if err != nil || !slices.Contains(routes.Short, name) {
		return "", false
	}
	return name + "." + names().Canonical(), true
}

// daemonLANRoutes reads the route table of the local daemon.
func daemonLANRoutes(ctx context.Context) (lanroute.Routes, error) {
	paths, err := localapi.CurrentPaths(max(os.Geteuid(), 0))
	if err != nil {
		return lanroute.Routes{}, err
	}
	client, err := localapi.NewClient(paths.SocketPath, 3*time.Second)
	if err != nil {
		return lanroute.Routes{}, err
	}
	return client.LANRoutes(ctx)
}

// lanSSHProxy opens the stream within the connection deadline, then copies.
func lanSSHProxy(cobraCommand *cobra.Command, open lanSSHOpen, host, portText string) error {
	port, err := strconv.ParseUint(strings.TrimSpace(portText), 10, 16)
	if err != nil || port == 0 {
		return managedssh.ErrSSHTargetInvalid
	}
	setupCtx, cancel := context.WithDeadline(cobraCommand.Context(), sshConnectDeadline(time.Now()))
	defer cancel()
	connection, err := open(setupCtx, host, uint16(port))
	if err != nil {
		return lanSSHOpenError(setupCtx, cobraCommand.Context(), host, uint16(port), err)
	}
	return proxySSHStream(cobraCommand, connection, false, nil)
}

// lanSSHOpenError says why the stream to host:port did not open, in the user's terms.
func lanSSHOpenError(setupCtx, parent context.Context, host string, port uint16, err error) error {
	if timedOut := sshSetupStepError(setupCtx, parent, host, "open stream", err); timedOut != err {
		return timedOut
	}
	// It already names the reason, the port and the host.
	if refusal := (*lanroute.Refusal)(nil); errors.As(err, &refusal) {
		return usageError{err: refusal, publicMessage: refusal.Message, refusal: true}
	}
	return explainSSHDial(host, err)
}

// lanSSHOperand reads pb ssh's operand as a LAN host: [user@]<service>.<machine>[.<ending>], or an address in place of
// the service for a host of a published subnet (a machine name has no dot). names is asked only for a dotted operand.
func lanSSHOperand(operand string, names func() sshnames.Endings) (host, user string, ok bool) {
	target, user, err := managedssh.ParseMachineTarget(operand)
	if err != nil || !strings.Contains(target, ".") || names == nil {
		return "", "", false
	}
	endings := names()
	if _, ok := endings.Cut(target); !ok {
		target += "." + endings.Canonical()
	}
	service, machine, err := managedssh.ParseServiceHost(target, endings)
	if err != nil {
		return "", "", false
	}
	return service + "." + machine + "." + endings.Canonical(), user, true
}

// printLANKnownHosts answers OpenSSH's KnownHostsCommand for a LAN host: the keys the user accepted for it under another
// ending, so the endings share one host identity and ask once. It never fails: OpenSSH would drop the connection, and
// without an answer it only asks as it does for any new host.
func printLANKnownHosts(cobraCommand *cobra.Command, names sshnames.Endings, name, host, portText string) {
	port, err := strconv.ParseUint(portText, 10, 16)
	home, homeErr := os.UserHomeDir()
	if err != nil || homeErr != nil {
		return
	}
	offered, _ := cobraCommand.Flags().GetString("key")
	lines, changed, err := managedssh.LANKnownHosts(managedssh.KnownHostsFiles(cobraCommand.Context(), home, host, uint16(port)), name, host, uint16(port), names, offered)
	if err != nil {
		return
	}
	if changed != "" {
		fmt.Fprintf(cobraCommand.ErrOrStderr(), "pb: %s shows another SSH host key than the one you accepted as %s. If you expected the change, remove the old key with `ssh-keygen -R \"%s\"` and retry.\n", host, changed, changed)
	}
	_, _ = cobraCommand.OutOrStdout().Write(lines)
}

// actionLANSSH is `pb ssh [user@]<service|address>.<machine>`: OpenSSH with pb's proxy for a LAN host. short: it is named without a machine.
func actionLANSSH(cobraCommand *cobra.Command, ctx *command.Context, host, operandUser string, short bool, passthrough []string, includePassthrough bool) error {
	flagUser, _ := cobraCommand.Flags().GetString("user")
	user, err := resolveSSHRequestedUser(operandUser, flagUser)
	if err != nil {
		return invocationError(err)
	}
	executable, err := os.Executable()
	if err != nil || strings.ContainsAny(executable, "'\"%") {
		return commandPreparationFailure{step: prepareSSHConfiguration, cause: errors.Join(errors.New("the pb executable path is unusable in an OpenSSH ProxyCommand"), err)}
	}
	environment, err := managedSSHEnvironment(ctx, os.Environ())
	if err != nil {
		return err
	}
	proxy := localdaemon.ManagedSSHProxyCommandFor(executable)
	if short {
		proxy += managedssh.ServiceArgument
	}
	arguments := lanOpenSSHArguments(proxy, host, user, passthrough, includePassthrough)
	return (managedssh.OpenSSHExecutor{}).Execute(cobraCommand.Context(), "ssh", arguments, environment)
}

// lanOpenSSHArguments are OpenSSH's arguments for `pb ssh [user@]<lan host>`: the proxy is named on the command line so
// the connection does not depend on the installed fragment, and the host keys stay the user's own.
func lanOpenSSHArguments(proxyCommand, host, user string, passthrough []string, includePassthrough bool) []string {
	destination := host
	if user != "" {
		destination = user + "@" + destination
	}
	arguments := []string{"-o", "ProxyCommand=" + proxyCommand, destination}
	if includePassthrough {
		arguments = append(arguments, passthrough...)
	}
	return arguments
}
