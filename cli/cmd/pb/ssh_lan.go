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
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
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

// Local API codes for a LAN stream the publisher's side refused (CONTRACT v1.3): the grant was denied by policy, or
// nothing answered at the LAN address (refused, timed out, unreachable).
const (
	lanAccessDeniedCode     = "lan_access_denied"
	lanNothingAnsweringCode = "lan_nothing_answering"
)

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
	var remote *localapi.RemoteError
	switch {
	case errors.Is(err, lanroute.ErrNotRouted):
		return &sshDialError{host + " is not a published service or inside a published subnet you can reach from this computer, or it is on this computer's own network; `pb service ls` lists what you can reach", err}
	case errors.As(err, &remote) && remote.Code == lanAccessDeniedCode:
		return &sshDialError{fmt.Sprintf("No access: port %d of %s is not allowed by your workspace's access rules", port, host), err}
	case errors.As(err, &remote) && remote.Code == lanNothingAnsweringCode:
		return &sshDialError{fmt.Sprintf("Nothing is answering on port %d of %s", port, host), err}
	}
	return explainSSHDial(host, err)
}

// lanSSHDirectCheck is the fragment's Match exec: exit 0 tells OpenSSH to connect on its own, any other exit (this
// one, or any failure) sends the connection to the proxy (managedssh.LANConnectsDirectly). It prints nothing.
func lanSSHDirectCheck(host, prefixes string, local func() []netip.Prefix) error {
	routed, err := managedssh.ParseLANPrefixes(prefixes)
	if err != nil || !managedssh.LANConnectsDirectly(host, routed, local()) {
		return exitCodeError{code: 1}
	}
	return nil
}

func isLANSSHOperand(operand string) bool {
	_, _, ok := lanSSHOperand(operand)
	return ok
}

// lanSSHOperand reads pb ssh's operand as a raw LAN address ([user@]ip).
func lanSSHOperand(operand string) (netip.Addr, string, bool) {
	target, user, err := managedssh.ParseMachineTarget(operand)
	if err != nil {
		return netip.Addr{}, "", false
	}
	address, err := netip.ParseAddr(target)
	return address, user, err == nil && address.Zone() == ""
}

// actionLANSSH is `pb ssh [user@]<ip>`: OpenSSH with pb's proxy for a raw LAN address.
func actionLANSSH(cobraCommand *cobra.Command, ctx *command.Context, operand string, passthrough []string, includePassthrough bool) error {
	address, operandUser, _ := lanSSHOperand(operand)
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
	arguments := lanOpenSSHArguments(localdaemon.ManagedSSHProxyCommandFor(executable), address, user, passthrough, includePassthrough)
	return (managedssh.OpenSSHExecutor{}).Execute(cobraCommand.Context(), "ssh", arguments, environment)
}

// lanOpenSSHArguments are OpenSSH's arguments for `pb ssh [user@]ip`: the proxy is named on the command line so the
// connection does not depend on the fragment's subnet list, and the host keys stay the user's own.
func lanOpenSSHArguments(proxyCommand string, address netip.Addr, user string, passthrough []string, includePassthrough bool) []string {
	destination := address.String()
	if user != "" {
		destination = user + "@" + destination
	}
	arguments := []string{"-o", "ProxyCommand=" + proxyCommand, destination}
	if includePassthrough {
		arguments = append(arguments, passthrough...)
	}
	return arguments
}
