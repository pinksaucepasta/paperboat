package main

import (
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	"github.com/spf13/cobra"
)

// mcpCobraCommand is pb mcp: publish an MCP server from this machine and connect agents to servers. A published
// server is a tunnel underneath (one engine, a distinct product, as with previews).
func mcpCobraCommand() *cobra.Command {
	root := &cobra.Command{Use: "mcp", Short: "Publish MCP servers and connect agents to them", Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(mcpPublishCommand(), mcpListCommand(), mcpStopCommand(), mcpToolsCommand(), mcpConnectCommand())
	return root
}

const defaultMCPPath = "/mcp"

func mcpPublishCommand() *cobra.Command {
	command := tunnelCommand("publish <name>", "Publish an MCP server on this machine to agents", cobra.ExactArgs(1),
		func(command *cobra.Command, args []string) error {
			path, _ := command.Flags().GetString("path")
			var tools []string
			if command.Flags().Changed("allow-tool") {
				tools, _ = command.Flags().GetStringArray("allow-tool")
				if tools == nil {
					tools = []string{}
				}
			}
			spec := &api.MCP{Path: path, AllowedTools: tools}
			if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?# \t") {
				return localArgumentError("--path must start with / and have no query or fragment, like /mcp")
			}
			if mcpgate.ValidTools(tools) != nil {
				return localArgumentError(fmt.Sprintf("--allow-tool names are 1-%d printable characters without spaces, at most %d, each once", mcpgate.MaxToolName, mcpgate.MaxTools))
			}
			return runTunnelCreate(command, args, spec)
		})
	command.Flags().Int("port", 0, "local TCP port the MCP server listens on (or use --from)")
	command.Flags().String("from", "", "origin URL: http, https, h2c or unix (instead of --port)")
	command.Flags().String("path", defaultMCPPath, "the server's Streamable HTTP path")
	command.Flags().Bool("team", false, "let the workspace's team members you give access use it (default: only you)")
	command.Flags().StringArray("allow-tool", nil, "allow only this tool name; repeat for more (default: every tool)")
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}

// mcpToolsLabel is the allowlist as the tables show it.
func mcpToolsLabel(allowed []string) string {
	switch {
	case allowed == nil:
		return "all"
	case len(allowed) == 0:
		return "none"
	}
	return fmt.Sprintf("%d allowed", len(allowed))
}

// mcpPublishHumanOutput names both ways in, and is plain that the cloud way ends TLS at Paperboat's edge.
func mcpPublishHumanOutput(result tunnelCreateOutput, spec *api.MCP) string {
	verb := "Published"
	if result.Replayed {
		verb = "Resumed"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s MCP server %s (%s)\n", verb, result.Tunnel.Name, result.Tunnel.ID)
	fmt.Fprintf(&out, "Local agents: pb mcp connect %s (end-to-end encrypted, uses your pb sign-in)\n", result.Tunnel.Name)
	if result.Tunnel.StableEndpoint != "" {
		fmt.Fprintf(&out, "Cloud agents: %s%s (HTTPS with OAuth; TLS ends at Paperboat's edge, so this path is not end-to-end encrypted)\n", result.Tunnel.StableEndpoint, spec.Path)
	} else {
		fmt.Fprintln(&out, "Cloud agents: waiting for a hostname under a verified domain (pb domain list)")
	}
	fmt.Fprintf(&out, "Tools: %s\n", mcpToolsLabel(spec.AllowedTools))
	if result.Pending {
		fmt.Fprintf(&out, "Status: pending (%s)", tunnelOperationHuman(result.Operation))
	} else {
		fmt.Fprintf(&out, "Status: %s", tunnelOperationHuman(result.Operation))
	}
	if result.Recovery != "" {
		fmt.Fprintf(&out, "\nNext: %s", result.Recovery)
	}
	return out.String()
}

func mcpStopCommand() *cobra.Command {
	command := tunnelCommand("stop <name|id>", "Stop publishing an MCP server", cobra.ExactArgs(1),
		func(command *cobra.Command, args []string) error {
			client, ctx, err := tunnelClient(command)
			if err != nil {
				return err
			}
			server, err := resolveMCPServer(ctx, client, args[0])
			if err != nil {
				return err
			}
			if !server.CanManage {
				return localArgumentError("you can use this MCP server but not stop it; ask the person who published it")
			}
			out, status, err := changeTunnelState(command, client, server.ID, "delete", func(current api.Tunnel) string {
				return fmt.Sprintf("Stop MCP server %s (%s)? Agents lose access now; the server on your machine keeps running.", current.Name, current.ID)
			})
			if err != nil {
				return err
			}
			return tunnelOutput(command, out, fmt.Sprintf("Stopped MCP server %s; status: %s", server.Name, status))
		})
	addYesFlag(command)
	tunnelMutationWaitFlags(command)
	tunnelJSONFlag(command)
	return command
}
