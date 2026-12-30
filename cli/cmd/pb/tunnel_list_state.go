package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

// tunnelAddress is the tunnel's stable public address, shown next to its name: an https link, or host:port when it
// serves only TCP or UDP ports.
// The name is only a label: renaming never changes the address.
func tunnelAddress(tunnel api.Tunnel) string {
	if tunnel.StableEndpoint == "" {
		return "-"
	}
	if tunnelEnded(tunnel) { // it answers nothing: not a link to click
		return strings.TrimPrefix(tunnel.StableEndpoint, "https://")
	}
	return tunnel.StableEndpoint
}

// tunnelEnded says a tunnel is past its end, which nothing undoes.
func tunnelEnded(tunnel api.Tunnel) bool {
	if tunnel.Lease != nil {
		return tunnel.Lease.EndpointState == "ended" || tunnel.Lease.State == "expired" || tunnel.Lease.State == "stopped" || tunnel.Lease.State == "owner_disconnected" || tunnel.ExpiresAt != nil && !tunnel.ExpiresAt.After(serverclock.Now())
	}
	return tunnel.DesiredState == "deleted" || tunnel.SummaryCode == "expired" || tunnel.SummaryCode == "stopped" || tunnel.SummaryCode == "tunnel_expired" || tunnel.ExpiresAt != nil && !tunnel.ExpiresAt.After(serverclock.Now())
}

// writeTunnelTable leaves the ID out of a list, where the name says which tunnel it is.
func writeTunnelTable(writer io.Writer, items []api.Tunnel, withID bool) error {
	if len(items) == 0 {
		_, err := io.WriteString(writer, "No tunnels. Make one with pb tunnel create web 3000.\n")
		return err
	}
	table := tabwriter.NewWriter(writer, 0, 4, 2, ' ', 0)
	line := func(id string, cells ...string) {
		if withID {
			cells = append(cells, id)
		}
		fmt.Fprintln(table, strings.Join(cells, "\t"))
	}
	line("ID", "NAME", "LINK", "ACCESS", "STATE")
	for _, item := range items {
		line(item.ID, item.Name, tunnelAddress(item), item.AccessMode, tunnelState(item))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	upgrade, choose := "", ""
	for _, item := range items {
		if item.PausedByPlan && item.UpgradeURL != "" {
			upgrade = "\nTunnels over the Free plan's limit start again by themselves when you upgrade: " + item.UpgradeURL + "\n"
			if tunnelv1.RunsOnFree(item.Protocols) {
				choose = "To choose which web tunnels run on Free, pause one and resume another.\n"
			}
		}
	}
	_, err := io.WriteString(writer, upgrade+choose)
	return err
}

// pausedByPlan is what every screen says about a tunnel its workspace's plan paused.
const pausedByPlan = "paused: over the Free plan's limit"

// tunnelState is what a list says about a tunnel: a temporary one also says so, with how it is doing.
func tunnelState(tunnel api.Tunnel) string {
	if tunnelEnded(tunnel) {
		return "ended"
	}
	if tunnel.PausedByPlan {
		return pausedByPlan
	}
	if tunnel.Lease == nil {
		return tunnel.DesiredState
	}
	state := "temporary, " + strings.ReplaceAll(tunnel.Lease.State, "_", " ")
	if link := shareLinkOf(tunnel, ""); link.deadline != nil && link.deadline.After(serverclock.Now()) {
		state += ", ends " + relativeTime(link.deadline)
	}
	return state
}

func tunnelListCommand() *cobra.Command {
	command := tunnelCommand("list", "List tunnels", cobra.NoArgs, func(command *cobra.Command, _ []string) error {
		cursor, _ := command.Flags().GetString("cursor")
		limit, _ := command.Flags().GetInt("limit")
		if limit < 1 || limit > 200 {
			return errors.New("limit must be between 1 and 200")
		}
		if len(cursor) > 4096 || strings.ContainsAny(cursor, "\x00\r\n") {
			return errors.New("cursor is invalid")
		}
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		out, err := retryTunnelRead(ctx, func() (api.TunnelPage, error) {
			return client.ListTunnelsV1(ctx, cursor, limit, inventoryFilters(command))
		})
		if err != nil {
			return err
		}
		if jsonOut, _ := command.Flags().GetBool("json"); jsonOut {
			return tunnelOutput(command, out, "")
		}
		if err := writeTunnelTable(command.OutOrStdout(), out.Items, false); err != nil {
			return err
		}
		writePageTotal(command.ErrOrStderr(), len(out.Items), out.Total, "tunnels")
		return writeInventoryContinuation(command, nil, out.NextCursor, limit)
	})
	command.Flags().String("cursor", "", "continue a previous page")
	command.Flags().Int("limit", 100, "maximum results (1-200)")
	inventoryFilterFlags(command)
	tunnelJSONFlag(command)
	return command
}

func tunnelShowCommand() *cobra.Command {
	command := tunnelCommand("show <tunnel>", "Show a tunnel", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		tunnelID, err := tunnelDependenciesOf(ctx).resolve(ctx, client, args[0])
		if err != nil {
			return err
		}
		out, err := retryTunnelRead(ctx, func() (api.Tunnel, error) {
			return client.GetTunnelV1(ctx, tunnelID)
		})
		if err != nil {
			return err
		}
		if jsonOutputRequested(command) {
			return tunnelOutput(command, out, "")
		}
		return writeTunnelTable(command.OutOrStdout(), []api.Tunnel{out}, true)
	})
	tunnelJSONFlag(command)
	return command
}

func tunnelStateCommand(action string) *cobra.Command {
	short := strings.ToUpper(action[:1]) + action[1:] + " a tunnel"
	if action == "pause" {
		short = "Pause new traffic while preserving tunnel identity and configuration"
	}
	if action == "resume" {
		short = "Resume new traffic for a preserved tunnel"
	}
	if action == "delete" {
		short = "Delete endpoints and routes while preserving user DNS records"
	}
	command := tunnelCommand(action+" <tunnel>", short, cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		tunnelID, err := tunnelDependenciesOf(ctx).resolve(ctx, client, args[0])
		if err != nil {
			return err
		}
		current, err := retryTunnelRead(ctx, func() (api.Tunnel, error) {
			return client.GetTunnelV1(ctx, tunnelID)
		})
		if err != nil {
			return err
		}
		if action == "delete" && current.Lease == nil { // a temporary one ends by itself anyway
			if err := confirmMutation(command, "tunnel-delete:"+current.ID+":"+current.ETag, fmt.Sprintf("Delete tunnel %s (%s)? Endpoints, routes and domain bindings will be removed. User-owned DNS records and audit history remain.", current.Name, current.ID)); err != nil {
				return err
			}
		}
		key, err := tunnelKey(ctx)
		if err != nil {
			return err
		}
		out, err := retryTunnelRead(ctx, func() (api.TunnelMutation, error) {
			return client.ChangeTunnelStateV1(tunnelHostProof(ctx, client, current), tunnelID, action, current.ETag, key)
		})
		if err != nil {
			return err
		}
		status := out.Tunnel.DesiredState
		if out.Operation.Schema != "" {
			out.Operation, err = waitForTunnelOperation(command, client, out.Operation)
			if err != nil {
				return err
			}
			status = tunnelOperationHuman(out.Operation)
		} else {
			expected := map[string]string{"delete": "deleted", "pause": "paused", "resume": "active"}[action]
			if out.Tunnel.ID != current.ID || out.Tunnel.DesiredState != expected {
				return api.ErrUnsafeTunnelResponse
			}
		}
		return tunnelOutput(command, out, fmt.Sprintf("%s tunnel %s; status: %s", tunnelActionPastTense(action), out.Tunnel.ID, status))
	})
	if action == "delete" {
		addYesFlag(command)
	}
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

func tunnelActionPastTense(action string) string {
	switch action {
	case "pause":
		return "Paused"
	case "resume":
		return "Resumed"
	case "delete":
		return "Deleted"
	case "remove":
		return "Removed"
	case "verify":
		return "Verified"
	case "drain":
		return "Drained"
	case "revoke":
		return "Revoked"
	default:
		return action
	}
}
