package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

type mcpConnectResult struct {
	Schema   string `json:"schema"`
	Kind     string `json:"kind"`
	ServerID string `json:"server_id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
}

// mcpConnectCommand is pb access machine for one MCP server: the same daemon dial and loopback proxy, aimed at the
// server's machine and port, so the pb sign-in is the only credential the agent needs.
func mcpConnectCommand() *cobra.Command {
	command := tunnelCommand("connect <name|id>", "Open a local URL for an MCP server over end-to-end encrypted access", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		listen, err := accessListenAddress(command)
		if err != nil {
			return err
		}
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		server, err := resolveMCPServer(ctx, client, args[0])
		if err != nil {
			return err
		}
		if server.DesiredState != "active" {
			return localArgumentError("this MCP server is " + server.DesiredState + " and cannot be reached")
		}
		runtime, machineID, err := accessDependenciesOf(ctx).machineRuntime(command, server.MachineID, server.OriginPort)
		if err != nil {
			return err
		}
		return serveMachinePort(command, runtime, machineID, server.OriginPort, listen, "MCP server "+server.Name, func(endpoint string) error {
			result := mcpConnectResult{Schema: "paperboat.mcp-connect/v1", Kind: "mcp_connect", ServerID: server.ID, Name: server.Name, URL: "http://" + endpoint + server.Path}
			return tunnelOutput(command, result, fmt.Sprintf("MCP server %s is available at %s\nPoint your agent's MCP client at this URL. Press Ctrl-C to close it.", server.Name, result.URL))
		})
	})
	command.Flags().String("listen", "127.0.0.1:0", "IP address and port to listen on (default: loopback, a free port); 0.0.0.0 opens it to your network")
	tunnelJSONFlag(command)
	return command
}
