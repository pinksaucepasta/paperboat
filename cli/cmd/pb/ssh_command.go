package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlifetime"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// parseSSHMachineOperand reads pb ssh's [user@]machine operand with the same rule as pb scp, sftp and rsync
// (managedssh.ParseMachineReference). The managed SSH domain is looked up only for a dotted operand, so a plain
// name or machine ID costs no lookup.
func parseSSHMachineOperand(value string, names func() sshnames.Endings) (target, username string, err error) {
	var endings sshnames.Endings
	if strings.Contains(value, ".") && names != nil {
		endings = names()
	}
	return managedssh.ParseMachineReference(value, endings)
}

func actionSSH(command *cobra.Command, args []string) error {
	return connectSSH(command, args, command.ArgsLenAtDash())
}

// connectSSH connects to args[0]; dash is how many arguments stood before --, less than 0 without one.
func connectSSH(command *cobra.Command, args []string, dash int) error {
	if len(args) == 0 && dash < 0 && !jsonOutputRequested(command) && hostDependenciesOf(command.Context()).isTerminal() {
		name, err := chooseTerminalMachine(command, "Connect with SSH")
		if err != nil {
			return err
		}
		return connectSSH(command, []string{name}, -1)
	}
	if len(args) == 0 || dash == 0 {
		return missingOperand(command, nil)
	}
	if dash > 1 || dash < 0 && len(args) != 1 {
		return localArgumentError("pb ssh takes one machine, and OpenSSH arguments after --." + commandExample(command))
	}
	ctx := actionContext(command, args)
	// Every stage up to the opened stream shares one deadline, the proxy OpenSSH starts included (sshConnectBudget).
	deadline := sshConnectDeadline(time.Now())
	connectCtx, cancelConnect := context.WithDeadline(command.Context(), deadline)
	defer cancelConnect()
	connect := *ctx
	connect.Context = connectCtx
	if err := refuseSSHWithoutAccount(os.Geteuid()); err != nil {
		return err
	}
	lookupNames := func() sshnames.Endings {
		names, _ := configuredManagedSSHNames(&connect)
		return names
	}
	if host, user, ok := lanSSHOperand(args[0], lookupNames); ok {
		return actionLANSSH(command, ctx, host, user, false, args[1:], dash == 1)
	}
	targetName, targetUser, err := parseSSHMachineOperand(args[0], lookupNames)
	if err != nil {
		return machineOperandError(err)
	}
	flagUser, _ := command.Flags().GetString("user")
	requestedUser, err := resolveSSHRequestedUser(targetUser, flagUser)
	if err != nil {
		return invocationError(err)
	}
	client, machine, target, err := resolveSSHCommandTargetWarm(&connect, targetName)
	if err != nil {
		if host, ok := shortLANHost(command.Context(), targetName, lookupNames); ok {
			return actionLANSSH(command, ctx, host, targetUser, true, args[1:], dash == 1)
		}
		return friendlyCommandError(err)
	}
	names, err := configuredManagedSSHNames(&connect)
	if err != nil {
		return err
	}
	destination, err := managedssh.ResolveDestination(managedssh.DestinationInput{AliasDomain: names.Canonical(), Alias: machine.Alias, RegisteredPort: target.Port, RequestedUser: requestedUser, RegisteredUser: target.OSUser, HasRegisteredUser: true, Platform: machine.Platform})
	if err != nil {
		return err
	}
	environment, err := managedSSHEnvironment(ctx, os.Environ())
	if err != nil {
		return err
	}
	environment = append(pbSSHEnvironment(environment), sshConnectDeadlineEnv+"="+deadline.Format(time.RFC3339Nano))
	if notice := agentForwardingNotice(machine.Platform, args[1:]); notice != "" {
		fmt.Fprintln(command.ErrOrStderr(), notice)
	}
	err = executeManagedSSH(command, &connect, client, machine, target, destination, args[1:], dash == 1, environment)
	// The daemon's view of the target's SSH explains a failed connection; a working one never waits for it.
	if sshConnectionFailed(err) {
		if notReady := sshTargetHealth(command.Context(), machine.ID, machine.Alias); notReady != nil {
			return notReady
		}
	}
	clientFor := func() (*api.Client, error) { return sshClientFor(ctx, client) }
	if changed := changedSSHHostFailure(command.Context(), machine, err, clientFor); changed != nil {
		return changed
	}
	explainSSHFailure(command, machine, err, clientFor)
	return err
}

// sshConnectionFailed reports a failed connection (OpenSSH's exit 255, or pb's own SSH client that could not connect),
// not a remote command's exit status.
func sshConnectionFailed(err error) bool {
	var native managedssh.NativeExitError
	if errors.As(err, &native) {
		return native.Code == 255
	}
	var remote exitCodeError
	return err != nil && !errors.As(err, &remote)
}

// changedSSHHostFailure is the refusal for a host key outside the active set when pb ran SSH itself (Windows
// `pb ssh <machine> -- <command>`): that failure is ErrKnownHosts, not OpenSSH's exit 255, so it gets the same
// trust-host answer pb ssh doctor gives. Any other failure returns nil.
func changedSSHHostFailure(ctx context.Context, machine api.UserMachine, err error, clientFor func() (*api.Client, error)) error {
	if !errors.Is(err, managedssh.ErrKnownHosts) {
		return nil
	}
	client, clientErr := clientFor()
	if clientErr != nil {
		return nil
	}
	return pendingHostKeyFailure(ctx, client, machine, err)
}

// explainSSHFailure follows a failed OpenSSH connection (exit 255) with its reason. Only then is the server
// needed; the warm path built no client.
func explainSSHFailure(command *cobra.Command, machine api.UserMachine, err error, clientFor func() (*api.Client, error)) {
	var exit managedssh.NativeExitError
	if !errors.As(err, &exit) || exit.Code != 255 {
		return
	}
	client, clientErr := clientFor()
	switch {
	case errors.Is(clientErr, config.ErrNoCredentials):
		// Signed out (pb logout, or the session revoked and removed): the host closed the session for it.
		fmt.Fprintf(command.ErrOrStderr(), "pb: "+signInEndedMessage+"\n", machine.Alias)
	case clientErr == nil && !explainRevokedSSHAccess(command, client, machine, err):
		if !explainSSHVersionSkew(command, client, client.Workspace(), machine) {
			explainChangedSSHHostIdentity(command, client, machine, err)
		}
	}
}

// explainSSHVersionSkew names an older machine behind a closed SSH stream. An older target resets the stream that carries
// a named workspace right after its header, so OpenSSH only sees the connection close. It reports whether it printed.
func explainSSHVersionSkew(command *cobra.Command, client machineVersionReader, workspace string, machine api.UserMachine) bool {
	if workspace == "" || workspace == "personal" {
		return false
	}
	skew := machineVersionSkew(command.Context(), client, machine)
	if skew == nil {
		return false
	}
	fmt.Fprintf(command.ErrOrStderr(), "pb: %s\n", skew.message)
	return true
}

const signInEndedMessage = "access to %s was revoked: this sign-in was ended. Run `pb login` to sign in again."

// explainRevokedSSHAccess follows an OpenSSH connection failure (exit 255) with the reason when it is a revocation: the
// host closes open sessions within seconds of the user's access ending, and OpenSSH itself only says the connection closed.
func explainRevokedSSHAccess(command *cobra.Command, client *api.Client, machine api.UserMachine, err error) bool {
	var exit managedssh.NativeExitError
	if !errors.As(err, &exit) || exit.Code != 255 {
		return false
	}
	reason := accessWithdrawn(command.Context(), client, machine, "managed_ssh")
	if reason != "" {
		fmt.Fprintf(command.ErrOrStderr(), "pb: %s\n", reason)
	}
	return reason != ""
}

// withdrawnCheck bounds that question after a connection ended.
const withdrawnCheck = 5 * time.Second

// accessWithdrawn says, for a connection that ended, that this account may not use machine's permission any more, or ""
// when Paperboat does not say so. It answers a read of the machine with 401 (this sign-in was revoked), 404
// user_machine_not_found (the machine is no longer visible to this account: its grant, the team share or the membership
// ended) or a machine whose permissions no longer include it. The managed-SSH host-key reads cannot tell these apart: they
// answer 404 for a missing pending set and for no access alike.
func accessWithdrawn(ctx context.Context, client *api.Client, machine api.UserMachine, permission string) string {
	if client == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, withdrawnCheck)
	defer cancel()
	current, err := client.GetUserMachine(ctx, machine.ID)
	return withdrawnReason(machine, permission, current, err)
}

// withdrawnReason is accessWithdrawn's reading of the server's answer about machine.
func withdrawnReason(machine api.UserMachine, permission string, current api.UserMachine, err error) string {
	var apiErr *api.APIError
	switch {
	case errors.Is(err, api.ErrUnauthenticated):
		return fmt.Sprintf(signInEndedMessage, machine.Alias)
	case api.IsMachineRemoved(err):
		return "access to " + machine.Alias + " ended: the machine was removed from your account."
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == "user_machine_not_found":
		return "access to " + machine.Alias + " was revoked: it is no longer shared with you. Ask its owner or team admin."
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden,
		err == nil && current.Ownership != "personal" && !slices.Contains(current.Permissions, permission):
		return "access to " + machine.Alias + " was revoked: your account no longer has permission to use it. Ask its owner or team admin."
	}
	return ""
}

// accessNotGiven is the reason a connection to machine never opened (cause) when the server says this account may not do
// action there, or nil. The account may never have been allowed to, so the words do not speak of a revocation.
func accessNotGiven(ctx context.Context, client *api.Client, machine api.UserMachine, permission, action string, cause error) error {
	var refused *api.APIError
	var unopened *localapi.RemoteError
	if client == nil || !(errors.As(cause, &refused) && refused.Code == "user_machine_not_found" ||
		errors.As(cause, &unopened) && (unopened.Code == "peer_stream_unavailable" || unopened.Code == "peer_transport_unavailable")) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, withdrawnCheck)
	defer cancel()
	current, err := client.GetUserMachine(ctx, machine.ID)
	var answer *api.APIError
	if errors.As(err, &answer) && answer.Status == http.StatusForbidden {
		return nil // a 403 is about the whole account (sign-in rules, plan), not this permission
	}
	reason := withdrawnReason(machine, permission, current, err)
	if reason == "" || err == nil && !current.PolicyOff(permission) {
		return nil
	}
	if err == nil {
		reason = "You may not " + action + " on " + machine.Alias + ". Ask its owner or team admin."
	}
	return accessEndedError{reason: reason, cause: cause, refused: true}
}

// explainChangedSSHHostIdentity follows an OpenSSH connection failure (exit 255) with what to do when the
// machine has published new host keys that are not trusted yet: OpenSSH itself only says the key changed
// and suggests editing known_hosts, which managed SSH does not use.
func explainChangedSSHHostIdentity(command *cobra.Command, client *api.Client, machine api.UserMachine, err error) {
	var exit managedssh.NativeExitError
	if !errors.As(err, &exit) || exit.Code != 255 || client == nil {
		return
	}
	generation := uint64(machine.InstallationGeneration)
	pending, pendingErr := client.ManagedSSHPendingHostKeys(command.Context(), machine.ID, generation)
	if pendingErr != nil || pending.Fingerprint == "" {
		return
	}
	fmt.Fprintf(command.ErrOrStderr(), "pb: %s\n", pendingSSHHostIdentityMessage(machine.Alias, pending.Fingerprint))
}

// pendingSSHHostIdentityMessage names a changed host identity that waits for the owner's trust, with the exact command.
func pendingSSHHostIdentityMessage(alias, fingerprint string) string {
	return fmt.Sprintf("%s published a new SSH host identity that is not trusted yet (pending %s). If you expected the change, trust it with `pb ssh trust-host %s --fingerprint %s`.", alias, fingerprint, alias, fingerprint)
}

func resolveSSHRequestedUser(targetUser, flagUser string) (string, error) {
	if flagUser != "" {
		if err := managedssh.ValidateUsername(flagUser); err != nil {
			return "", err
		}
	}
	if flagUser != "" && targetUser != "" && flagUser != targetUser {
		return "", managedssh.ErrSSHUsernameConflict
	}
	if flagUser != "" {
		return flagUser, nil
	}
	return targetUser, nil
}

func openSSHArguments(destination managedssh.Destination, identity, passthrough []string, includePassthrough bool) []string {
	arguments := append(openSSHSecurityArguments(destination), identity...)
	if destination.Port != 22 {
		arguments = append(arguments, "-p", strconv.Itoa(int(destination.Port)))
	}
	arguments = append(arguments, destination.User+"@"+destination.Host)
	if includePassthrough {
		arguments = append(arguments, passthrough...)
	}
	return arguments
}

// openSSHSecurityArguments pins the managed key (public key only, nothing to type) for the user who
// set pb up. Any other user gets none of it: OpenSSH authenticates them as usual with their own
// agent, keys or a password prompt, over the same Paperboat transport.
func openSSHSecurityArguments(destination managedssh.Destination) []string {
	if !destination.Managed {
		return nil
	}
	return []string{
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", "PreferredAuthentications=publickey",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
	}
}

// windowsLoopbackOpenSSHArguments are ssh.exe's arguments for the Windows loopback connection (pb ssh without a
// command). It overrides Hostname with 127.0.0.1, so the managed fragment's `Match host` group does not apply and
// the managed identity is passed here instead (identity: managedssh.ManagedIdentityArguments). The host keys come from
// knownHosts, a file pb ssh wrote, so OpenSSH starts no pb KnownHostsCommand.
func windowsLoopbackOpenSSHArguments(destination managedssh.Destination, port uint16, knownHosts string, identity, passthrough []string, includePassthrough bool) []string {
	arguments := openSSHSecurityArguments(destination)
	if destination.Managed {
		arguments = append(arguments, identity...)
	}
	arguments = append(arguments,
		"-o", "ProxyCommand=none",
		"-o", "Hostname=127.0.0.1",
		"-o", "HostKeyAlias="+destination.Host,
	)
	arguments = append(arguments, managedssh.KnownHostsFileArguments(knownHosts)...)
	arguments = append(arguments,
		"-p", strconv.Itoa(int(port)),
		destination.User+"@"+destination.Host,
	)
	if includePassthrough {
		arguments = append(arguments, passthrough...)
	}
	return arguments
}

func actionSSHProxy(command *cobra.Command, _ []string) error {
	host, _ := command.Flags().GetString("host")
	if err := processlifetime.ArmParentDeath(command.Context()); err != nil {
		return err
	}
	portText, _ := command.Flags().GetString("port")
	proxyUser, _ := command.Flags().GetString("user")
	if err := managedssh.ValidateUsername(proxyUser); err != nil {
		return err
	}
	// The connection's one deadline (its parent pb ssh's, else a whole budget), shorter than OpenSSH's banner timer, so a
	// stalled step fails with pb's name for it instead of OpenSSH's "timed out during banner exchange".
	setupCtx, cancelSetup := context.WithDeadline(command.Context(), sshConnectDeadline(time.Now()))
	defer cancelSetup()
	if service, _ := command.Flags().GetBool("service"); service {
		return proxyShortLANSSH(command, actionContext(command, nil), host, portText)
	}
	step := "resolve target"
	named := func(err error) error { return sshSetupStepError(setupCtx, command.Context(), host, step, err) }
	ctx := actionContext(command, nil)
	setupCommand := *ctx
	setupCommand.Context = setupCtx
	ctx = &setupCommand
	names, alias, machine, target, resolvedClient, err := sshProxyTarget(ctx, host)
	if service, lanMachine, serviceErr := managedssh.ParseServiceHost(host, names); errors.Is(err, managedssh.ErrSSHAliasInvalid) && serviceErr == nil {
		return proxyLANSSH(command, ctx, service+"."+lanMachine+"."+names.Canonical(), portText)
	}
	if err != nil {
		if timedOut := named(err); timedOut != err {
			return timedOut
		}
		return friendlyCommandError(err)
	}
	// resolvedClient is set when the machine came from the server, not the daemon's inventory (a machine added since
	// its last refresh).
	step = "refresh host keys"
	machine, noHostKeys := freshenSSHHostKeys(setupCtx, machine, machine.Alias+"."+names.Canonical(), target.Port, resolvedClient == nil, func() (api.UserMachine, error) {
		_, refreshed, _, err := resolveSSHCommandTargetWarm(ctx, alias)
		return refreshed, err
	})
	if noHostKeys {
		fmt.Fprintf(command.ErrOrStderr(), "pb: %s has not published its SSH host keys yet. Check that sshd is installed and running there; a new sshd is picked up within about 30 seconds. `pb ssh doctor %s` shows the state.\n", machine.Alias, machine.Alias)
	}
	if _, err := managedssh.ResolveDestination(managedssh.DestinationInput{AliasDomain: names.Canonical(), Alias: machine.Alias, RegisteredPort: target.Port, RequestedUser: proxyUser, RegisteredUser: target.OSUser, HasRegisteredUser: true, Platform: machine.Platform}); err != nil {
		return err
	}
	if _, err := managedssh.ValidateDestinationPort(portText, target.Port); err != nil {
		return err
	}
	d, err := buildDeps(ctx)
	if err != nil {
		return err
	}
	if d.peerApplications == nil {
		return errors.New("Paperboat peer transport is unavailable")
	}
	operationID := newSSHOperationID()
	defer releaseOperationCredentials(command.Context(), d, machine.ID, operationID, "managed_ssh")
	descriptor := pendingSSHDescriptor(machine, operationID)
	workspace, err := workspaceForCommandContext(ctx)
	if err != nil {
		return err
	}
	// Bounds only the stream setup: a dial to an offline target otherwise waits until OpenSSH gives up.
	step = "open stream"
	open := func(openCtx context.Context) (io.ReadWriteCloser, error) {
		return openSSHStream(openCtx, func(attemptCtx context.Context) (tunnel.Conn, error) {
			return d.peerApplications.DialSSH(attemptCtx, sshConnectInfo(machine, descriptor, workspace, proxyUser), operationID)
		})
	}
	connection, err := open(setupCtx)
	if err != nil {
		// Tried first: a listed "offline" can be stale. Only a failed dial to a machine marked offline is named as such.
		if !machine.Online {
			return offlineMachineError(machine.Alias)
		}
		if timedOut := named(err); timedOut != err {
			return timedOut
		}
		// Under pb ssh the parent explains a failed connection with the same health once OpenSSH exits.
		if os.Getenv(sshMessageOwnerEnv) == "" {
			if notReady := sshTargetHealth(command.Context(), machine.ID, machine.Alias); notReady != nil {
				return notReady
			}
		}
		if resolvedClient != nil {
			if skew := explainMachineVersionSkew(command.Context(), resolvedClient, machine, resolvedClient.Workspace(), err); skew != err {
				return skew
			}
		}
		return explainSSHDial(machine.Alias, err)
	}
	return proxySSHStream(command, awaitSSHAccess(setupCtx, sshAccessWait, connection, open), true, func(inputClosed bool) {
		explainEndedSSHProxy(command, machine, inputClosed, func() (*api.Client, error) { return sshClientFor(ctx, nil) })
	})
}

// proxySSHStream copies between OpenSSH (the proxy's stdin/stdout) and the opened stream until either side ends.
// refusals: the stream may start with pb's refusal line (copySSHStream). ended, when set, runs after the copy with
// whether OpenSSH closed its input first.
func proxySSHStream(command *cobra.Command, connection io.ReadWriteCloser, refusals bool, ended func(inputClosed bool)) error {
	halfCloser, ok := connection.(interface{ CloseWrite() error })
	if !ok {
		_ = connection.Close()
		return tunnel.ErrInputEOFUnsupported
	}
	defer connection.Close()
	go func() {
		<-command.Context().Done()
		_ = connection.Close()
	}()
	input := &eofTracker{Reader: command.InOrStdin()}
	err := copySSHStream(connection, halfCloser, input, command.OutOrStdout(), refusals)
	if ended != nil {
		ended(input.sawEOF())
	}
	return finishSSHProxy(command.Context(), err, input.sawEOF())
}

// sshProxyTarget resolves the proxy's target: from its parent pb ssh when that passed one for host (no snapshot read),
// else from the daemon's snapshot or the server, waiting out a machine that is offline for a moment. client is set when
// the machine came from the server.
func sshProxyTarget(ctx *command.Context, host string) (names sshnames.Endings, alias string, machine api.UserMachine, target api.ManagedSSHTarget, client *api.Client, err error) {
	names, machine, fromParent := parentSSHTarget(host)
	if !fromParent {
		if names, err = configuredManagedSSHNames(ctx); err != nil {
			return sshnames.Endings{}, "", api.UserMachine{}, api.ManagedSSHTarget{}, nil, err
		}
	}
	if alias, err = managedssh.ParseAliasHost(host, names); err != nil || fromParent {
		return names, alias, machine, warmSSHTarget(machine), nil, err
	}
	mayReturn := func(err error) bool { return machineOfflineError(err) && !offlineForLong(machine) }
	_, err = retryWhile(ctx.Context, timingsOf(ctx.Context).machineBlipGrace, mayReturn, func() (struct{}, error) {
		var resolveErr error
		client, machine, target, resolveErr = resolveSSHCommandTargetWarm(ctx, alias)
		return struct{}{}, resolveErr
	})
	return names, alias, machine, target, client, err
}

// finishSSHProxy is the proxy's result. A session that ended normally (OpenSSH closed its input, or exited and took the
// proxy's context with it) closes the stream under the copy loop; that read or write on a closed stream is the end of
// the session, not a failure, and must not print Paperboat's generic network text after a successful `ssh host cmd`.
// A closed-stream error with neither of those is a real mid-session failure and is kept.
func finishSSHProxy(ctx context.Context, err error, inputClosed bool) error {
	if errors.Is(err, net.ErrClosed) && (inputClosed || ctx.Err() != nil) {
		return nil
	}
	return err
}

// eofTracker remembers that OpenSSH closed the proxy's input.
type eofTracker struct {
	io.Reader
	eof atomic.Bool
}

func (t *eofTracker) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	if err == io.EOF {
		t.eof.Store(true)
	}
	return n, err
}

func (t *eofTracker) sawEOF() bool { return t.eof.Load() }

// sshMessageOwnerEnv is set by `pb ssh` for the OpenSSH it runs (and so for its ProxyCommand): pb ssh explains the
// failure itself once OpenSSH exits, so the proxy stays silent and the user reads the message once. A plain `ssh`
// has no pb around it and the proxy prints it.
const sshMessageOwnerEnv = "PAPERBOAT_SSH_MESSAGE_OWNER"

// pbSSHEnvironment marks the environment of the OpenSSH that `pb ssh` runs.
func pbSSHEnvironment(environment []string) []string {
	return append(environment, sshMessageOwnerEnv+"=1")
}

// explainEndedSSHProxy says why the stream ended when the host closed it while OpenSSH still held it open: OpenSSH shows
// this ProxyCommand's stderr, and alone it only prints a broken pipe. An ordinary logout closes OpenSSH's side
// first, so it asks nothing and prints nothing; a stream closed for another reason prints nothing either.
func explainEndedSSHProxy(command *cobra.Command, machine api.UserMachine, inputClosed bool, clientFor func() (*api.Client, error)) {
	if inputClosed || os.Getenv(sshMessageOwnerEnv) != "" {
		return
	}
	explainSSHFailure(command, machine, managedssh.NativeExitError{Code: 255}, clientFor)
}

// sshDialError names why pb's ProxyCommand could not open the SSH stream, in pb's words.
type sshDialError struct {
	message string
	cause   error
}

func (e *sshDialError) Error() string { return e.message }
func (e *sshDialError) Unwrap() error { return e.cause }

func explainSSHDial(alias string, err error) error {
	var remote *localapi.RemoteError
	switch {
	case errors.Is(err, localapi.ErrTransportUnavailable):
		return &sshDialError{"this computer's Paperboat service is not running; start it (`pb status` shows it), then retry", err}
	case errors.As(err, &remote) && remote.Code == maintenance.Code: // the service's sentence says it all
		return &sshDialError{remote.Message, err}
	case errors.As(err, &remote) && remote.Code == "peer_transport_unavailable", sshDialTimedOut(err):
		return &sshDialError{"Paperboat could not reach " + alias + ": it may be offline, or its Paperboat service is not running; check it in `pb status`", err}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) {
		return &sshDialError{"this computer's Paperboat service dropped the connection while opening the SSH stream to " + alias + " (step: open stream); retry", err}
	}
	// Any other network error would reach the generic "Paperboat is unreachable" text, which hides that the dial to the
	// local service (not Paperboat) failed and where.
	var network net.Error
	if errors.As(err, &network) {
		return &sshDialError{"opening the SSH stream to " + alias + " through this computer's Paperboat service failed (step: open stream): " + api.BoundedServerMessage(err.Error()), err}
	}
	return err
}

// sshHandoverBlip is a dial failure that a moment later no longer applies: the peer transport was lost or is not
// there yet. A refusal, a timeout or a stopped local service is not.
func sshHandoverBlip(err error) bool {
	var remote *localapi.RemoteError
	return errors.Is(err, tunnel.ErrTransportLost) || errors.As(err, &remote) && remote.Code == "peer_transport_unavailable"
}

// retrySSHDial repeats a dial that failed before any byte reached the target until the connection deadline while the
// failure is a blip: the peer transport lost or not there yet (a network handover, or a machine paired seconds ago),
// the target not yet accepting this machine, or the local service dropping the setup connection. The server already
// called the target online, so wait for it instead of failing the user's first command.
func retrySSHDial(ctx context.Context, dial func() (tunnel.Conn, error)) (tunnel.Conn, error) {
	return retryWhile(ctx, timeLeft(ctx), func(err error) bool { return sshHandoverBlip(err) || sshFirstDialBlip(err) }, dial)
}

// errSSHDialAttemptStalled marks a stream open that returned nothing within its share of the connection deadline while
// the deadline still had time: the request is abandoned (the daemon drops its setup when the client hangs up) and
// redialed on a new local API connection, instead of waiting on one stuck request until OpenSSH's banner timer fires.
var errSSHDialAttemptStalled = errors.New("SSH stream open stalled")

// openSSHStream opens the SSH stream within setupCtx, the connection deadline. The target's carrier restarts for a pb
// update: a dial that finds its transport closed is repeated, and an attempt that stalls is abandoned and redialed.
func openSSHStream(setupCtx context.Context, dial func(context.Context) (tunnel.Conn, error)) (tunnel.Conn, error) {
	return retrySSHDial(setupCtx, func() (tunnel.Conn, error) { return dialSSHAttempt(setupCtx, dial) })
}

// timeLeft is what remains of ctx's deadline (a whole budget without one).
func timeLeft(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return time.Until(deadline)
	}
	return sshConnectBudget
}

// sshSetupStepError names the step that was running when the connection deadline ran out, or left too little for
// another stream open after a stalled one; any other error is returned unchanged.
func sshSetupStepError(setupCtx, parent context.Context, host, step string, err error) error {
	outOfTime := errors.Is(setupCtx.Err(), context.DeadlineExceeded) || errors.Is(err, errSSHDialAttemptStalled)
	if err == nil || !outOfTime || parent.Err() != nil {
		return err
	}
	return &sshDialError{fmt.Sprintf("Paperboat could not open the SSH connection to %s within %s (step: %s); retry, and run `pb doctor` if this continues", host, sshConnectBudget, step), err}
}

// dialSSHAttempt gives one stream open half of what is left of the connection deadline, so a stalled open leaves time
// for a redial and no attempt outlasts the deadline (a warm open takes well under a second, a cold one a few).
func dialSSHAttempt(ctx context.Context, dial func(context.Context) (tunnel.Conn, error)) (tunnel.Conn, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeLeft(ctx)/2)
	defer cancel()
	connection, err := dial(attemptCtx)
	if err != nil && attemptCtx.Err() != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: %w", errSSHDialAttemptStalled, err)
	}
	return connection, err
}

func sshFirstDialBlip(err error) bool {
	if errors.Is(err, errSSHDialAttemptStalled) {
		return true
	}
	var remote *localapi.RemoteError
	if errors.As(err, &remote) {
		return remote.StatusCode == http.StatusServiceUnavailable && remote.Code == "peer_stream_unavailable"
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// sshConnectBudget is the one deadline of a managed SSH connection, shared by every stage inside pb: pb ssh resolving
// the target and its certificate, then the proxy OpenSSH starts (it gets the deadline in sshConnectDeadlineEnv)
// resolving, refreshing host keys and opening the stream. It stays under OpenSSH's 20 s banner timer and the local
// API's 20 s request bound, so pb, not OpenSSH, names the step that ran out.
var sshConnectBudget = 15 * time.Second

// sshConnectDeadlineEnv carries pb ssh's connection deadline to the proxy its OpenSSH starts.
const sshConnectDeadlineEnv = "PAPERBOAT_SSH_CONNECT_DEADLINE"

// sshConnectDeadline is the deadline of the connection this process works for: its parent pb ssh's when that passed
// one, and never later than a whole budget from now (a plain ssh has no parent).
func sshConnectDeadline(now time.Time) time.Time {
	deadline := now.Add(sshConnectBudget)
	if parent, err := time.Parse(time.RFC3339Nano, os.Getenv(sshConnectDeadlineEnv)); err == nil && parent.Before(deadline) {
		return parent
	}
	return deadline
}

// sshDialTimedOut is a dial to the target that got no answer in time: the target, not Paperboat, is unreachable.
func sshDialTimedOut(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

func copySSHProxy(connection io.ReadWriteCloser, halfCloser interface{ CloseWrite() error }, input io.Reader, output io.Writer) error {
	return copySSHStream(connection, halfCloser, input, output, true)
}

// copySSHStream copies both ways. refusals reads pb's refusal line first; a stream to a LAN host carries only that
// host's bytes, so it never reads one (the host could send an unbounded line).
func copySSHStream(connection io.ReadWriteCloser, halfCloser interface{ CloseWrite() error }, input io.Reader, output io.Writer, refusals bool) error {
	type inputResult struct {
		copyErr       error
		closeWriteErr error
	}
	inputDone := make(chan inputResult, 1)
	go func() {
		_, copyErr := io.Copy(connection, input)
		inputDone <- inputResult{copyErr: copyErr, closeWriteErr: halfCloser.CloseWrite()}
	}()
	remote := bufio.NewReader(connection)
	if refusals {
		if refused := managedssh.ReadRefusal(remote); refused != nil {
			return refused
		}
	}
	copied, outputErr := io.Copy(output, remote)
	// A remote end with no byte at all: the stream ended before any banner or refusal line.
	var closed error
	if copied == 0 {
		closed = managedssh.ErrSSHServerClosed
	}
	if outputErr != nil && !errors.Is(outputErr, io.EOF) {
		return outputErr
	}
	// Remote EOF terminates ProxyCommand even when OpenSSH deliberately keeps
	// its input pipe open until the proxy exits. Input EOF still half-closes the
	// stream above and permits all remaining remote output to drain first.
	select {
	case result := <-inputDone:
		// The authenticated remote EOF is authoritative. A concurrent local
		// half-close can observe any platform-specific socket shutdown error after
		// that EOF; this is normal full-duplex shutdown, not a failed SSH
		// transport. Input-copy failures remain authoritative because bytes may
		// have been lost before the remote EOF.
		if result.copyErr != nil {
			return result.copyErr
		}
		return closed
	case <-time.After(25 * time.Millisecond):
		// Keep remote EOF bounded when OpenSSH intentionally leaves stdin open,
		// while giving an already-failed input copy a deterministic chance to
		// publish its authoritative transport error.
		return closed
	}
}

func actionSSHKnownHosts(command *cobra.Command, _ []string) error {
	host, _ := command.Flags().GetString("host")
	portText, _ := command.Flags().GetString("port")
	ctx := actionContext(command, nil)
	names, err := configuredManagedSSHNames(ctx)
	if err != nil {
		return err
	}
	if service, _ := command.Flags().GetBool("service"); service {
		if name, err := managedssh.ParseShortServiceHost(host, names); err == nil {
			printLANKnownHosts(command, names, name, host, portText)
		}
		return nil
	}
	alias, err := managedssh.ParseAliasHost(host, names)
	if service, lanMachine, serviceErr := managedssh.ParseServiceHost(host, names); err != nil && serviceErr == nil {
		printLANKnownHosts(command, names, service+"."+lanMachine, host, portText)
		return nil
	}
	if err != nil {
		return err
	}
	client, machine, target, err := resolveSSHCommandTargetWarm(ctx, alias)
	if err != nil {
		return friendlyCommandError(err)
	}
	if _, err := managedssh.ValidateDestinationPort(portText, target.Port); err != nil {
		return err
	}
	hostKeys := machine.SSHHostKeys // from the daemon's inventory
	if len(hostKeys) == 0 {
		if client, err = sshClientFor(ctx, client); err != nil {
			return err
		}
		set, err := client.ManagedSSHHostKeys(command.Context(), machine.ID, uint64(machine.InstallationGeneration))
		if err != nil {
			return friendlyCommandError(err)
		}
		hostKeys = set.Keys
	}
	keys, err := managedssh.ParseHostPublicKeys(hostKeys)
	if err != nil {
		return err
	}
	knownHosts, err := managedssh.FormatKnownHosts(host, target.Port, keys)
	if err != nil {
		return err
	}
	_, err = command.OutOrStdout().Write(knownHosts)
	return err
}

func actionSSHTrustHost(command *cobra.Command, args []string) error {
	client, machine, _, err := resolveSSHCommandTarget(actionContext(command, args), args[0])
	if err != nil {
		return friendlyCommandError(err)
	}
	return trustSSHHost(command, client, machine)
}

func trustSSHHost(command *cobra.Command, client *api.Client, machine api.UserMachine) error {
	generation := uint64(machine.InstallationGeneration)
	active, err := client.ManagedSSHHostKeys(command.Context(), machine.ID, generation)
	if err != nil {
		return friendlyCommandError(err)
	}
	pending, err := client.ManagedSSHPendingHostKeys(command.Context(), machine.ID, generation)
	if err != nil {
		return friendlyCommandError(err)
	}
	fingerprint, _ := command.Flags().GetString("fingerprint")
	fingerprint = strings.TrimSpace(fingerprint)
	jsonOutput, _ := command.Flags().GetBool("json")
	if fingerprint != "" && fingerprint != pending.Fingerprint {
		return localArgumentError("--fingerprint does not match the pending SSH host identity of " + machine.Alias + " (" + pending.Fingerprint + "); nothing was trusted.")
	}
	if fingerprint == "" {
		if jsonOutput {
			return localArgumentError("ssh trust-host with --json requires the exact --fingerprint")
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("interactive confirmation is required; pass the exact --fingerprint")
		}
		fmt.Fprintf(command.ErrOrStderr(), "Current SSH host: %s\nPending SSH host: %s\nTrust the pending host identity? [y/N] ", active.Fingerprint, pending.Fingerprint)
		answer, readErr := bufio.NewReader(command.InOrStdin()).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		answer = strings.ToLower(strings.TrimSpace(answer))
		if answer != "y" && answer != "yes" {
			return errors.New("SSH host trust was not changed")
		}
		fingerprint = pending.Fingerprint
	}
	_, err = client.PromoteManagedSSHHostKeys(command.Context(), machine.ID, pending.SetID, fingerprint, newIdempotencyKey(), generation)
	if err != nil {
		return friendlyCommandError(err)
	}
	// pb ssh reads host keys from the daemon's machine list: refresh it so the next pb ssh offers the
	// trusted set at once instead of the old one.
	if err := sshDependenciesOf(command.Context()).refreshInventory(command.Context()); err != nil {
		fmt.Fprintf(command.ErrOrStderr(), "pb: trusted, but this computer's machine list did not refresh yet; `pb ssh %s` can need a few seconds.\n", machine.Alias)
	}
	if jsonOutput {
		return writeCLIJSON(command.OutOrStdout(), map[string]any{"machine": map[string]string{"id": machine.ID, "alias": machine.Alias}, "fingerprint": fingerprint, "trusted": true})
	}
	fmt.Fprintf(command.OutOrStdout(), "Trusted SSH host identity for %s (%s)\n", machine.Alias, fingerprint)
	return nil
}

// managedSSHNames are the endings the server publishes, checked before any of them reaches OpenSSH.
func managedSSHNames(ctx context.Context, client *api.Client) (sshnames.Endings, error) {
	lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	configuration, err := client.ClientConfiguration(lookup)
	if err != nil {
		return sshnames.Endings{}, fmt.Errorf("discover managed SSH domain: %w", err)
	}
	names, err := sshnames.New(configuration.LocalAccessBaseDomain, configuration.SSHEndings)
	if err != nil {
		return sshnames.Endings{}, fmt.Errorf("server returned an invalid managed SSH domain: %w", err)
	}
	return names, nil
}

// configuredManagedSSHNames are the managed SSH endings from the daemon's snapshot (no request), else from the server.
func configuredManagedSSHNames(ctx *command.Context) (sshnames.Endings, error) {
	if snapshot, err := hostDependenciesOf(ctx.Context).warmSnapshot(ctx.Context); err == nil {
		if names := snapshot.SSHNames(); names.Canonical() != "" {
			return names, nil
		}
	}
	dependencies, err := buildDeps(ctx)
	if err != nil {
		return sshnames.Endings{}, err
	}
	client, err := sshAPIClient(ctx, dependencies)
	if err != nil {
		return sshnames.Endings{}, err
	}
	return managedSSHNames(ctx.Context, client)
}

// sshWindowsAgentForwardingMessage is printed when `pb ssh -A` targets a Windows machine. Microsoft's sshd cannot forward an
// agent (Win32-OpenSSH #1461, #1865: session.c hardcodes /tmp/ssh-XXX and the AF_UNIX server bind is refused), so the session
// goes on without one.
const sshWindowsAgentForwardingMessage = "Agent forwarding isn't available on Windows machines (Microsoft OpenSSH limitation); port forwarding works."

// agentForwardingNotice is the line to print before the session starts: only a Windows machine asked to forward an agent.
func agentForwardingNotice(platform string, args []string) string {
	if strings.EqualFold(platform, "windows") && requestsAgentForwarding(args) {
		return sshWindowsAgentForwardingMessage
	}
	return ""
}

// opensshOptionsFirst reports whether the arguments after `--` start with an OpenSSH option (-N, -L, -o ...). They are for ssh,
// not a remote command: a Windows client then hands them to ssh.exe instead of running them through its in-process command client.
func opensshOptionsFirst(args []string) bool {
	return len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-"
}

// requestsAgentForwarding reports whether OpenSSH arguments ask for agent forwarding: -A (alone or inside a flag cluster)
// or -o ForwardAgent=yes, before the remote command starts. A later -a turns it off again.
func requestsAgentForwarding(args []string) bool {
	const withValue = "BbcDEeFIiJLlmOopQRSWw" // OpenSSH flags whose value is the rest of the word or the next one
	forwarding := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--" || !strings.HasPrefix(argument, "-") || argument == "-" {
			break
		}
		for position := 1; position < len(argument); position++ {
			flag := argument[position]
			if flag == 'A' {
				forwarding = true
			} else if flag == 'a' {
				forwarding = false
			} else if strings.IndexByte(withValue, flag) >= 0 {
				value := argument[position+1:]
				if value == "" && index+1 < len(args) {
					index++
					value = args[index]
				}
				if flag == 'o' {
					if name, setting, ok := strings.Cut(strings.NewReplacer("=", " ").Replace(value), " "); ok && strings.EqualFold(name, "ForwardAgent") {
						forwarding = strings.EqualFold(strings.TrimSpace(setting), "yes")
					}
				}
				break
			}
		}
	}
	return forwarding
}
