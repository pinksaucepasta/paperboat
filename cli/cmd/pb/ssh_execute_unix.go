//go:build !windows

package main

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/spf13/cobra"
)

// executeManagedSSH runs OpenSSH with the managed fragment. The managed user's certificate is made fresh here, in this
// process, and the fragment's certificate helper is skipped (managedssh.CertificateReadyEnvironment): it would be one
// more cold pb process per connection.
func executeManagedSSH(cobraCommand *cobra.Command, ctx *command.Context, client *api.Client, machine api.UserMachine, target api.ManagedSSHTarget, destination managedssh.Destination, passthrough []string, includePassthrough bool, environment []string) error {
	if err := requireManagedSSHConfiguration(); err != nil {
		return err
	}
	var identity []string
	if destination.Managed {
		if _, err := ensureSSHCertificate(ctx, client, machine, target); err != nil {
			return friendlyCommandError(err)
		}
		environment = append(environment, managedssh.CertificateReadyEnvironment(destination.Alias)+"=1")
		// Not left to the fragment: the daemon writes a machine's group once it is in its list, a moment after access to it
		// was given, and without the group OpenSSH offers no managed key.
		paths, err := hostDependenciesOf(cobraCommand.Context()).daemonPaths()
		if err != nil {
			return err
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return commandPreparationFailure{step: prepareMachineUser, cause: err}
		}
		agentSocket, err := managedssh.InstalledAgentSocket(paths.RuntimeRoot)
		if err != nil {
			return commandPreparationFailure{step: prepareMachineUser, cause: err}
		}
		identity = managedssh.ManagedIdentityArguments(agentSocket, managedssh.ManagedIdentityPublicKeyPath(home), managedssh.ManagedCertificatePath(home, machine.Alias))
	}
	if client == nil { // resolved from the daemon's snapshot: the proxy need not read it again
		environment = append(environment, sshParentTargetEntry(destination.Host, destination.AliasDomain, machine))
	}
	return (managedssh.OpenSSHExecutor{}).Execute(cobraCommand.Context(), "ssh", openSSHArguments(destination, identity, passthrough, includePassthrough), environment)
}
