//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// windowsSSHDependencies are the edges of managed SSH on Windows that tests replace: the command dependencies, the
// local daemon check and the terminal test on the command's input.
type windowsSSHDependencies struct {
	buildDeps       func(*command.Context) (*deps, error)
	requireDaemon   func(context.Context, *config.Config) error
	isInputTerminal func(int) bool
}

func defaultWindowsSSHDependencies() windowsSSHDependencies {
	return windowsSSHDependencies{buildDeps: buildDeps, requireDaemon: requireLocalDaemonService, isInputTerminal: term.IsTerminal}
}

func windowsSSHDependenciesOf(ctx context.Context) windowsSSHDependencies {
	return dependenciesIn(ctx, defaultWindowsSSHDependencies)
}

func executeManagedSSH(cobraCommand *cobra.Command, ctx *command.Context, client *api.Client, machine api.UserMachine, liveTarget api.ManagedSSHTarget, destination managedssh.Destination, passthrough []string, includePassthrough bool, environment []string) error {
	client, err := sshClientFor(ctx, client)
	if err != nil {
		return friendlyCommandError(err)
	}
	d, err := windowsManagedSSHDependencies(ctx)
	if err != nil {
		return err
	}
	if d.peerApplications == nil {
		return errors.New("Paperboat peer transport is unavailable")
	}
	var (
		hostKeys      []string
		identity      config.ManagedSSHIdentity
		remoteCommand string
		knownHosts    string
	)
	inProcess := includePassthrough && !opensshOptionsFirst(passthrough)
	if inProcess {
		remoteCommand, err = windowsSSHRemoteCommand(passthrough)
		if err != nil {
			return invocationError(err)
		}
		active, err := client.ManagedSSHHostKeys(ctx.Context, machine.ID, uint64(machine.InstallationGeneration))
		if err != nil {
			return friendlyCommandError(err)
		}
		hostKeys = append([]string(nil), active.Keys...)
		store, err := config.ProfileStoreFor(d.cfg)
		if err != nil {
			return err
		}
		profile, err := store.Load(d.cfg.ServerURL)
		if err != nil {
			return err
		}
		identity, err = store.ManagedSSHIdentity(d.cfg.ServerURL, profile.Account.ID)
		if err != nil {
			return err
		}
		if identity.Signer, err = sshCertificateSigner(ctx, client, machine, liveTarget, identity.Signer); err != nil {
			return friendlyCommandError(err)
		}
	} else {
		if destination.Managed {
			if _, err := ensureSSHCertificate(ctx, client, machine, liveTarget); err != nil {
				return friendlyCommandError(err)
			}
		}
		if knownHosts, err = writeWindowsSSHKnownHosts(ctx.Context, client, machine, destination); err != nil {
			return err
		}
		defer os.Remove(knownHosts)
	}
	operationID := newSSHOperationID()
	defer releaseOperationCredentials(cobraCommand.Context(), d, machine.ID, operationID, "managed_ssh")
	descriptor := pendingSSHDescriptor(machine, operationID)
	connectInfo := sshConnectInfo(machine, descriptor, client.Workspace(), destination.User)
	// The connection deadline bounds only the open: the stream outlives the dial's context, as the proxy's does.
	open := func(openCtx context.Context) (io.ReadWriteCloser, error) {
		return d.peerApplications.DialSSH(openCtx, connectInfo, operationID)
	}
	connection, err := open(ctx.Context)
	if err != nil {
		return err
	}
	connection = awaitSSHAccess(ctx.Context, sshAccessWait, connection, open)
	if inProcess {
		input, err := windowsSSHCommandInput(ctx.Context, cobraCommand.InOrStdin())
		if err != nil {
			_ = connection.Close()
			return err
		}
		err = managedssh.RunSSHCommand(cobraCommand.Context(), connection, managedssh.SSHCommandConfig{
			Address: net.JoinHostPort(destination.Host, strconv.Itoa(int(destination.Port))),
			User:    destination.User, Command: remoteCommand, Signer: identity.Signer,
			AuthorizedHostKeys: hostKeys, Input: input,
			Output: cobraCommand.OutOrStdout(), ErrorOutput: cobraCommand.ErrOrStderr(),
		})
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			status := exitErr.ExitStatus()
			if status < 0 || status > 255 {
				status = 255
			}
			return exitCodeError{code: status}
		}
		return err
	}
	stream, ok := connection.(managedssh.LoopbackSSHStream)
	if !ok {
		_ = connection.Close()
		return tunnel.ErrInputEOFUnsupported
	}
	home, err := os.UserHomeDir()
	if err != nil {
		_ = connection.Close()
		return commandPreparationFailure{step: prepareMachineUser, cause: err}
	}
	defer connection.Close()
	agentSocket, err := managedssh.InstalledAgentSocket("")
	if err != nil {
		return commandPreparationFailure{step: prepareMachineUser, cause: err}
	}
	identityArguments := managedssh.ManagedIdentityArguments(agentSocket, managedssh.ManagedIdentityPublicKeyPath(home), managedssh.ManagedCertificatePath(home, machine.Alias))
	return (managedssh.LoopbackOpenSSHExecutor{}).Execute(cobraCommand.Context(), "ssh", func(port uint16) []string {
		return windowsLoopbackOpenSSHArguments(destination, port, knownHosts, identityArguments, passthrough, includePassthrough)
	}, environment, stream)
}

// writeWindowsSSHKnownHosts writes the machine's host keys, named by its alias (the connection sets HostKeyAlias), to a
// file for ssh.exe, as Tailscale writes known_hosts from its CLI (~/ref/tailscale/cmd/tailscale/cli/ssh.go:99-102),
// so OpenSSH starts no pb KnownHostsCommand. The keys come from the daemon's machine list, else from the server.
func writeWindowsSSHKnownHosts(ctx context.Context, client *api.Client, machine api.UserMachine, destination managedssh.Destination) (string, error) {
	hostKeys := machine.SSHHostKeys
	if len(hostKeys) == 0 {
		set, err := client.ManagedSSHHostKeys(ctx, machine.ID, uint64(machine.InstallationGeneration))
		if err != nil {
			return "", friendlyCommandError(err)
		}
		hostKeys = set.Keys
	}
	keys, err := managedssh.ParseHostPublicKeys(hostKeys)
	if err != nil {
		return "", err
	}
	lines, err := managedssh.FormatKnownHostsForAlias(destination.Host, destination.Port, keys)
	if err != nil {
		return "", err
	}
	//paperboat:allow-source-policy atomic-replacement owner=managedssh reason=private-known-hosts-removed-after-use
	file, err := os.CreateTemp("", "paperboat-known-hosts-*")
	if err != nil {
		return "", commandPreparationFailure{step: prepareSSHConfiguration, cause: err}
	}
	_, err = file.Write(lines)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", commandPreparationFailure{step: prepareSSHConfiguration, cause: err}
	}
	return file.Name(), nil
}

func windowsSSHRemoteCommand(values []string) (string, error) {
	if len(values) == 0 || len(values) > 4096 {
		return "", errors.New("SSH command is missing or too large")
	}
	total := len(values) - 1
	for _, value := range values {
		if strings.ContainsRune(value, 0) || len(value) > 1<<20 {
			return "", errors.New("SSH command contains an invalid argument")
		}
		total += len(value)
		if total > 1<<20 {
			return "", errors.New("SSH command is too large")
		}
	}
	return strings.Join(values, " "), nil
}

type windowsSSHOwnedInput struct {
	file *os.File
	once sync.Once
}

func windowsSSHCommandInput(ctx context.Context, input io.Reader) (io.ReadCloser, error) {
	if input == nil {
		return nil, nil
	}
	file, ok := input.(*os.File)
	if !ok {
		if closer, ok := input.(io.ReadCloser); ok {
			return closer, nil
		}
		return io.NopCloser(input), nil
	}
	if windowsSSHDependenciesOf(ctx).isInputTerminal(int(file.Fd())) {
		return nil, nil
	}
	process := windows.CurrentProcess()
	var duplicate windows.Handle
	if err := windows.DuplicateHandle(process, windows.Handle(file.Fd()), process, &duplicate, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	owned := os.NewFile(uintptr(duplicate), "paperboat-ssh-command-stdin")
	if owned == nil {
		_ = windows.CloseHandle(duplicate)
		return nil, errors.New("duplicate SSH command input")
	}
	return &windowsSSHOwnedInput{file: owned}, nil
}

func (input *windowsSSHOwnedInput) Read(value []byte) (int, error) {
	if input == nil || input.file == nil {
		return 0, os.ErrClosed
	}
	return input.file.Read(value)
}

func (input *windowsSSHOwnedInput) Close() error {
	if input == nil || input.file == nil {
		return nil
	}
	var err error
	input.once.Do(func() {
		_ = windows.CancelIoEx(windows.Handle(input.file.Fd()), nil)
		err = input.file.Close()
	})
	return err
}

func windowsManagedSSHDependencies(ctx *command.Context) (*deps, error) {
	edges := windowsSSHDependenciesOf(ctx.Context)
	d, err := edges.buildDeps(ctx)
	if err != nil {
		return nil, err
	}
	if err := edges.requireDaemon(ctx.Context, d.cfg); err != nil {
		return nil, fmt.Errorf("prepare local peer transport: %w", err)
	}
	return d, nil
}
