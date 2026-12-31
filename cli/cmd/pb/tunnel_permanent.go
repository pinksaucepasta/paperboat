package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

func tunnelMakePermanentCommand() *cobra.Command {
	command := &cobra.Command{Use: "make-permanent <tunnel>", Short: "Keep a temporary tunnel: same link, no time limit", Args: commandArgs(cobra.ExactArgs(1)), SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, args []string) error {
			name, _ := command.Flags().GetString("name")
			if command.Flags().Changed("name") {
				if err := validateTunnelCreateName(name); err != nil {
					return localArgumentError(err.Error())
				}
			}
			client, ctx, err := tunnelClient(command)
			if err != nil {
				return err
			}
			id, err := tunnelDependenciesOf(ctx).resolve(ctx, client, args[0])
			if err != nil {
				return err
			}
			out, err := makeTunnelPermanent(ctx, command, id, name)
			if err != nil {
				return err
			}
			return tunnelOutput(command, out, permanentTunnelText(out.Tunnel))
		}}
	command.Flags().String("name", "", "name of the tunnel it becomes (default: the first part of its address)")
	command.Flags().Bool("json", false, "print the tunnel it became as JSON")
	return command
}

// makeTunnelPermanent turns the temporary tunnel into a lasting one in place, for the command and every screen.
func makeTunnelPermanent(ctx context.Context, command *cobra.Command, id, name string) (api.TunnelMutation, error) {
	client, err := tunnelDependenciesOf(ctx).client(command)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	tunnel, err := client.GetTunnelV1(ctx, id)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	if tunnel.Lease == nil && !tunnelEnded(tunnel) {
		return api.TunnelMutation{}, localArgumentError("Tunnel " + tunnel.Name + " is permanent already.")
	}
	key, err := tunnelKey(ctx)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	return retryTunnelRead(ctx, func() (api.TunnelMutation, error) {
		return client.MakeTunnelPermanent(ctx, tunnel, name, key)
	})
}

func permanentTunnelText(tunnel api.Tunnel) string {
	return fmt.Sprintf("The link is permanent now, as tunnel %s: %s\nIts address, access and domains stay the same, and it has no time limit. Manage it with `pb tunnel show %s`.", tunnel.Name, tunnelAddress(tunnel), tunnel.Name)
}

// permanentName is the name a temporary tunnel gets when it is made permanent and nobody chooses: the first label of its address.
func permanentName(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	name, _, _ := strings.Cut(parsed.Hostname(), ".")
	if validateTunnelCreateName(name) != nil {
		return ""
	}
	return name
}

// isSharedFile: a temporary tunnel of one Inbox file or folder, which has no app behind it and cannot become a lasting one.
func isSharedFile(target string) bool { return strings.HasPrefix(target, "file://") }

// becameTunnel reports whether the tunnel was made lasting. The watch may not have seen it yet when something else ended
// the command (Ctrl+C, too, so ctx may be canceled): the first call asks the server.
func (c *temporaryDomainLeaseClient) becameTunnel(ctx context.Context, tunnelID string) bool {
	if !c.permanent.Load() && !c.askedPermanent {
		c.askedPermanent = true
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = c.Get(ctx, tunnelID)
	}
	return c.permanent.Load()
}

// endPermanentTunnel is how `pb tunnel 3000` ends once its temporary tunnel became a lasting one: the watch of the lease, the owner
// session, the domains or Ctrl+C may end it first, so every end asks the server once.
func endPermanentTunnel(command *cobra.Command, leases *temporaryDomainLeaseClient, tunnelID string, said, jsonOutput bool, ended error) error {
	if said {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(command.Context()), 5*time.Second)
	defer cancel()
	if !leases.becameTunnel(command.Context(), tunnelID) {
		return ended
	}
	name := tunnelID
	if tunnel, err := leases.client.GetTunnelV1(ctx, tunnelID); err == nil {
		name = tunnel.Name
	}
	writer := command.OutOrStdout()
	if jsonOutput {
		writer = command.ErrOrStderr() // stdout holds the one temporary tunnel resource
	}
	_, err := fmt.Fprintf(writer, "The time limit is gone: the link stays up as tunnel %s.\n", name)
	return err
}
