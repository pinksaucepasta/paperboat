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

func previewMakePermanentCommand() *cobra.Command {
	command := &cobra.Command{Use: "make-permanent <preview>", Short: "Make a preview permanent: same link, no time limit", Args: commandArgs(cobra.ExactArgs(1)), SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, args []string) error {
			name, _ := command.Flags().GetString("name")
			if command.Flags().Changed("name") {
				if err := validateTunnelCreateName(name); err != nil {
					return localArgumentError(err.Error())
				}
			}
			out, err := makePreviewPermanent(command.Context(), command, args[0], name)
			if err != nil {
				return err
			}
			return tunnelOutput(command, out, permanentPreviewText(out.Tunnel))
		}}
	command.Flags().String("name", "", "name of the tunnel it becomes (default: the first part of its address)")
	command.Flags().Bool("json", false, "print the tunnel it became as JSON")
	return command
}

// makePreviewPermanent turns the preview into a tunnel in place, for the command and every screen.
func makePreviewPermanent(ctx context.Context, command *cobra.Command, id, name string) (api.TunnelMutation, error) {
	client, err := tunnelDependenciesOf(ctx).client(command)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	lease, err := client.GetPreviewLease(ctx, id)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	key, err := tunnelKey(ctx)
	if err != nil {
		return api.TunnelMutation{}, err
	}
	return retryTunnelRead(ctx, func() (api.TunnelMutation, error) {
		return client.MakePreviewPermanent(ctx, lease, name, key)
	})
}

func permanentPreviewText(tunnel api.Tunnel) string {
	return fmt.Sprintf("The link is permanent now, as tunnel %s: %s\nIts address, access and domains stay the same, and it has no time limit. Manage it with `pb tunnel show %s`.", tunnel.Name, tunnelAddress(tunnel), tunnel.Name)
}

// permanentName is the name a preview's tunnel gets when nobody chooses: the first label of its address.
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

// isSharedFile: a preview of one Inbox file, which has no app behind it and cannot become a tunnel.
func isSharedFile(target string) bool { return strings.HasPrefix(target, "file://") }

// becameTunnel is the tunnel the preview was made permanent as, "" when it was not. The watch may not have seen it yet when
// something else ended the preview (Ctrl+C, too, so ctx may be canceled): the first call asks the server.
func (c *previewDomainLeaseClient) becameTunnel(ctx context.Context, previewID string) string {
	if c.permanentTunnel() == "" && !c.askedPermanent {
		c.askedPermanent = true
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = c.Get(ctx, previewID)
	}
	return c.permanentTunnel()
}

// endPermanentPreview is how `pb preview` ends once its preview became a tunnel: the watch of the lease, the owner
// session, the domains or Ctrl+C may end it first, so every end asks the server once.
func endPermanentPreview(command *cobra.Command, leases *previewDomainLeaseClient, previewID string, said, jsonOutput bool, ended error) error {
	if said {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(command.Context()), 5*time.Second)
	defer cancel()
	tunnelID := leases.becameTunnel(command.Context(), previewID)
	if tunnelID == "" {
		return ended
	}
	name := tunnelID
	if tunnel, err := leases.client.GetTunnelV1(ctx, tunnelID); err == nil {
		name = tunnel.Name
	}
	writer := command.OutOrStdout()
	if jsonOutput {
		writer = command.ErrOrStderr() // stdout holds the one preview resource
	}
	_, err := fmt.Fprintf(writer, "This preview was made permanent: the link stays up as tunnel %s.\n", name)
	return err
}
