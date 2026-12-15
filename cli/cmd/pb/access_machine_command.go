package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	daemonpb "github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc/proto"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatepreviewproxy"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const accessMachineMaximumConnections = 128

var errAccessMachineInvalid = errors.New("invalid machine access request")

type accessMachineRuntime interface {
	DialMachine(context.Context, string, int) (net.Conn, error)
	Close() error
}

type accessMachineResult struct {
	Schema        string `json:"schema"`
	Kind          string `json:"kind"`
	MachineID     string `json:"machine_id"`
	RemotePort    int    `json:"remote_port"`
	ListenAddress string `json:"listen_address"`
}

// machineLocator is the local daemon's view of the machines it reaches. The daemon owns the
// machine's native peer identity, so a second process must not open its own peer session.
type machineLocator interface {
	ResolveMachine(context.Context, string) (*daemonpb.MachineAddress, error)
	Close() error
}

var newAccessMachineLocator = func(ctx context.Context, accountID string) (machineLocator, error) {
	client, err := daemonrpc.NewClient(ctx, "")
	if err != nil {
		return nil, err
	}
	return accountLocator{Client: client, accountID: accountID}, nil
}

// accountLocator asks the daemon on behalf of one signed-in account; the daemon refuses any other.
type accountLocator struct {
	*daemonrpc.Client
	accountID string
}

func (l accountLocator) ResolveMachine(ctx context.Context, query string) (*daemonpb.MachineAddress, error) {
	return l.Client.ResolveMachine(ctx, query, l.accountID)
}

// daemonAccessMachineRuntime reaches a machine service through the daemon's assigned-address
// forward, which carries the same per-connection exact-port grant as `pb access` itself.
type daemonAccessMachineRuntime struct {
	locator machineLocator
}

func (r *daemonAccessMachineRuntime) DialMachine(ctx context.Context, machineID string, port int) (net.Conn, error) {
	address, err := r.locator.ResolveMachine(ctx, machineID)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(address.GetAssignedIp(), strconv.Itoa(port)))
}

func (r *daemonAccessMachineRuntime) Close() error { return r.locator.Close() }

func newProductionAccessMachineRuntime(command *cobra.Command, selector string, port int) (accessMachineRuntime, string, error) {
	commandContext := actionContext(command, []string{selector})
	commandContext.Context = command.Context()
	dependencies, err := buildDeps(commandContext)
	if err != nil {
		return nil, "", err
	}
	if dependencies.cfg.ServerURL == "" {
		return nil, "", errors.New("Paperboat server is not configured; set server_url or use --server")
	}
	_, err = dependencies.auth.Credential()
	if err != nil {
		if errors.Is(err, config.ErrNoCredentials) || errors.Is(err, config.ErrSecretNotFound) {
			return nil, "", err
		}
		return nil, "", &accessMachineStepError{step: "loading this computer's Paperboat sign-in", action: "Run `pb doctor`, then sign in again with `pb login` if it reports the sign-in.", cause: err}
	}
	client, err := newWorkspaceAPIClient(commandContext, dependencies.cfg.ServerURL, dependencies.auth)
	if err != nil {
		return nil, "", err
	}
	machine, err := resolveUserMachine(command.Context(), client, selector)
	if err != nil {
		return nil, "", err
	}
	accountID, err := daemoncmd.CurrentAccountID(command)
	if err != nil {
		return nil, "", &accessMachineStepError{step: "reading the signed-in account", action: "Run `pb status`; sign in with `pb login` if no account is shown.", cause: err}
	}
	locator, err := newAccessMachineLocator(command.Context(), accountID)
	if err != nil {
		return nil, "", &accessMachineStepError{step: "reaching the local Paperboat service", action: "Run `pb service start`, then retry.", cause: err}
	}
	if err := waitForMachineService(command.Context(), locator, machine.ID, port); err != nil {
		err = explainTeamPrivateAccess(command.Context(), client, machine, err)
		if rejection, refused := err.(commandRejection); refused {
			// The refusal is the whole answer; only a failed cleanup may accompany it.
			rejection.cause = locator.Close()
			return nil, "", rejection
		}
		return nil, "", rejectDaemonAccount(errors.Join(err, locator.Close()))
	}
	return &daemonAccessMachineRuntime{locator: locator}, machine.ID, nil
}

func accessMachineCobraCommandV1() *cobra.Command {
	command := &cobra.Command{
		Use:   "machine <machine>",
		Short: "Forward a local port to an authorized machine service",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE:  runAccessMachine,
	}
	command.Flags().Int("port", 0, "TCP port on the machine (required, 1-65535)")
	_ = command.MarkFlagRequired("port")
	command.Flags().String("listen", "127.0.0.1:0", "IP address and port to listen on (default: loopback, a free port); 0.0.0.0 opens it to your network")
	tunnelJSONFlag(command)
	return command
}

// accessMachineStepError names the step of `pb access machine` that failed, its cause and what to do. A
// generic "could not finish the command" hid the cause of the private-access P0 (repro, 2026-10-26).
type accessMachineStepError struct {
	step, action string
	cause        error
}

func (e *accessMachineStepError) Error() string {
	cause := "unknown cause"
	if e.cause != nil {
		cause = e.cause.Error()
	}
	return "Machine access failed while " + e.step + ": " + cause + ". " + e.action
}

func (e *accessMachineStepError) Unwrap() error { return e.cause }

// accessListenAddress is the checked --listen of a command that opens a local listener; a LAN address is warned about.
func accessListenAddress(command *cobra.Command) (string, error) {
	listen, _ := command.Flags().GetString("listen")
	listen, err := literalListenAddress(listen)
	if err != nil {
		// The refusal names its reason: a generic failure left users unable to tell which flag was wrong (X-19).
		return "", usageError{err: fmt.Errorf("%w: --listen must be an IP address and port", errAccessMachineInvalid),
			publicMessage: "--listen must be an IP address and port such as 127.0.0.1:8080, [::1]:8080 or 0.0.0.0:8080"}
	}
	listenWarning(command, listen)
	return listen, nil
}

// serveMachinePort forwards a local listener to one port of a machine until the command is cancelled. announce runs once
// the listener is open and receives its host:port; what names the target in a failure.
func serveMachinePort(command *cobra.Command, runtime accessMachineRuntime, machineID string, port int, listen, what string, announce func(endpoint string) error) error {
	proxy, err := privatepreviewproxy.Start(command.Context(), privatepreviewproxy.Config{
		ListenAddress: listen, MaximumConnections: accessMachineMaximumConnections,
		Failed: func(reference string) {
			fmt.Fprintf(command.ErrOrStderr(), "pb: A forwarded connection failed. Support reference: %s.\n", reference)
		},
		Dial: func(ctx context.Context) (io.ReadWriteCloser, error) {
			return runtime.DialMachine(ctx, machineID, port)
		},
	})
	if err != nil {
		return errors.Join(&accessMachineStepError{step: fmt.Sprintf("opening authorized access to %s port %d", what, port), action: "Run `pb doctor` and retry; include the support reference if it continues.", cause: err}, runtime.Close())
	}
	endpoint := strings.TrimPrefix(proxy.URL, "http://")
	if parsed, parseErr := url.Parse(proxy.URL); parseErr == nil && parsed.Host != "" {
		endpoint = parsed.Host
	}
	if err = announce(endpoint); err != nil {
		return errors.Join(err, proxy.Close(), runtime.Close())
	}
	if err := errors.Join(proxy.Wait(), proxy.Close(), runtime.Close()); err != nil {
		return err
	}
	// Ctrl-C ends the session as a cancellation (exit 130), as `pb access tunnel` does; a cleanup failure outranks it.
	return command.Context().Err()
}

func runAccessMachine(command *cobra.Command, args []string) error {
	port, _ := command.Flags().GetInt("port")
	if port < 1 || port > 65535 {
		return usageError{err: fmt.Errorf("%w: --port must be between 1 and 65535", errAccessMachineInvalid), publicMessage: "--port must be between 1 and 65535"}
	}
	listen, err := accessListenAddress(command)
	if err != nil {
		return err
	}
	runtime, machineID, err := accessDependenciesOf(command.Context()).machineRuntime(command, args[0], port)
	if err != nil {
		return err
	}
	return serveMachinePort(command, runtime, machineID, port, listen, args[0], func(endpoint string) error {
		result := accessMachineResult{Schema: "paperboat.machine-access/v1", Kind: "machine_access", MachineID: machineID, RemotePort: port, ListenAddress: endpoint}
		return tunnelOutput(command, result, fmt.Sprintf("Machine access to %s port %s is listening on %s", args[0], strconv.Itoa(port), endpoint))
	})
}

// A just-started service is reachable only once the daemon publishes its forward. Wait on the
// daemon's own listing of the machine. The server has already listed it, so a machine the daemon does not
// list yet (a grant made a moment ago, before its next inventory refresh) is waited for like a port;
// still unlisted at the deadline, it is offline or not approved.
func waitForMachineService(ctx context.Context, locator machineLocator, machine string, port int) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(config.PeerConnectTimeoutMilliseconds)*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		address, err := locator.ResolveMachine(ctx, machine)
		unknown := status.Code(err) == codes.NotFound
		switch {
		case status.Code(err) == codes.PermissionDenied:
			return daemoncmd.DaemonRequestFailure(err)
		case unknown:
		case err != nil && ctx.Err() == nil && status.Code(err) != codes.DeadlineExceeded:
			return &accessMachineStepError{step: "reading the machine from the local Paperboat service", action: "Run `pb status` and `pb doctor`, then retry.", cause: err}
		case err == nil && slices.Contains(address.GetForwardedPorts(), int32(port)):
			return nil
		}
		select {
		case <-ctx.Done():
			if unknown {
				return fmt.Errorf("%w: %q", resolver.ErrMachineNotFound, machine)
			}
			return &accessMachineStepError{step: fmt.Sprintf("waiting for the machine to offer port %d", port), action: "Start the service on that machine and check automatic discovery with `pb doctor`.", cause: ctx.Err()}
		case <-ticker.C:
		}
	}
}

// teamAccessReader is the part of the API client that explains why a shared machine's port is
// not offered to this account.
type teamAccessReader interface {
	Workspace() string
	GetTeam(context.Context, string) (api.Team, error)
}

// explainTeamPrivateAccess replaces "service not published" with the real reason when the machine
// is reached through a team: the member lacks the machine's private_access permission, or the team
// has private access turned off. Both make the server leave the machine's ports out of what the
// daemon is offered, which otherwise looks like a service that is simply not running.
func explainTeamPrivateAccess(ctx context.Context, client teamAccessReader, machine api.UserMachine, cause error) error {
	workspace := client.Workspace()
	if workspace == "" || workspace == "personal" {
		return cause
	}
	// The team setting comes first: with it off the server drops private_access from every member's
	// permissions, so checking Permissions first would blame a missing grant.
	team, err := client.GetTeam(ctx, workspace)
	if err == nil && !team.AllowPrivateAccess {
		return commandRejection{reason: commandRejectPrivateAccessTeamOff}
	}
	if !slices.Contains(machine.Permissions, "private_access") {
		return commandRejection{reason: commandRejectPrivateAccessNoPermission}
	}
	return cause
}
