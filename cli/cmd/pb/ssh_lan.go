package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/spf13/cobra"
)

// SSH to published LAN services (contract §5, v1.3): the managed OpenSSH fragment sends `<svc>.<machine>.<domain>` and
// raw addresses inside published subnets to `pb __ssh-proxy`, which asks the daemon's LAN route table for one
// authorized stream to host:port (any port: the grant's policy check decides) and copies OpenSSH's bytes over it.
// Prior art: tailscale/cmd/tailscale/cli/nc.go (a ProxyCommand that asks the local daemon to dial host:port).

// lanSSHOpen opens one authorized stream to host:port through the daemon's route table (localapi.Client.OpenLAN).
type lanSSHOpen func(ctx context.Context, host string, port uint16) (net.Conn, error)

// proxyLANSSH is `pb __ssh-proxy` for a service name or a raw LAN address.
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
	// A refused grant or a LAN address nobody answers on already names the port and host (lanroute.Refusal).
	if refusal := (*lanroute.Refusal)(nil); errors.As(err, &refusal) {
		return refusal
	}
	if errors.Is(err, lanroute.ErrNotRouted) {
		return &sshDialError{fmt.Sprintf("%s (port %d) is not a published service or inside a published subnet you can reach from this computer, or it is on this computer's own network; `pb service ls` lists what you can reach", host, port), err}
	}
	return explainSSHDial(host, err)
}

// lanSSHDirectCheck is the fragment's Match exec: exit 0 tells OpenSSH to connect on its own, any other exit (this
// one, or any failure) sends the connection to the proxy (managedssh.LANConnectsDirectly). It prints nothing.
func lanSSHDirectCheck(host, prefixes string, local func() ([]netip.Prefix, bool)) error {
	routed, err := managedssh.ParseLANPrefixes(prefixes)
	networks, ok := local()
	if err != nil || !ok || !managedssh.LANConnectsDirectly(host, routed, networks) {
		return exitCodeError{code: 1}
	}
	return nil
}

// lanSSHOperand reads pb ssh's operand as a LAN host: [user@]<ip>, or [user@]<svc>.<machine>[.<domain>] (a machine
// name has no dot, so two labels name a service). domain is asked only for a dotted operand that is no IP.
func lanSSHOperand(operand string, domain func() string) (host, user string, ok bool) {
	target, user, err := managedssh.ParseMachineTarget(operand)
	if err != nil {
		return "", "", false
	}
	if address, err := netip.ParseAddr(target); err == nil {
		return address.Unmap().String(), user, address.Zone() == ""
	}
	if !strings.Contains(target, ".") || domain == nil {
		return "", "", false
	}
	suffix := domain()
	if strings.Count(target, ".") == 1 && suffix != "" {
		target += "." + suffix
	}
	service, machine, err := managedssh.ParseServiceHost(target, suffix)
	if err != nil {
		return "", "", false
	}
	return service + "." + machine + "." + suffix, user, true
}

// actionLANSSH is `pb ssh [user@]<ip|svc.machine>`: OpenSSH with pb's proxy for a LAN host.
func actionLANSSH(cobraCommand *cobra.Command, ctx *command.Context, host, operandUser string, passthrough []string, includePassthrough bool) error {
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
	arguments := lanOpenSSHArguments(localdaemon.ManagedSSHProxyCommandFor(executable), host, user, passthrough, includePassthrough)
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
