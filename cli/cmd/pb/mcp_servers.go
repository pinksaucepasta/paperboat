package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	"github.com/spf13/cobra"
)

func mcpNotFound(code, message string) error {
	return &api.APIError{Status: http.StatusNotFound, Code: code, ServerMessage: message + " (" + code + "). Run `pb mcp list` to see the MCP servers you can use."}
}

// resolveMCPServer finds the one MCP server a name or ID selects among the servers the caller may use.
func resolveMCPServer(ctx context.Context, client *api.Client, selector string) (api.MCPServer, error) {
	if !validTunnelCLIName(selector, 63) && !validTunnelCLIResourceID(selector) {
		return api.MCPServer{}, localArgumentError("name the MCP server by its name or ID, as `pb mcp list` shows")
	}
	var found []api.MCPServer
	cursor := ""
	seen := map[string]bool{cursor: true}
	for page := 0; page < 10; page++ {
		out, err := retryTunnelRead(ctx, func() (api.MCPServerPage, error) {
			return client.ListMCPServersV1(ctx, cursor, 200, url.Values{"q": {selector}})
		})
		if err != nil {
			return api.MCPServer{}, err
		}
		for _, server := range out.Items {
			if server.ID == selector || server.Name == selector {
				found = append(found, server)
			}
		}
		if out.NextCursor == "" {
			switch len(found) {
			case 0:
				return api.MCPServer{}, mcpNotFound("mcp_server_not_found", "The MCP server was not found")
			case 1:
				// The listing may be stale: the server's own record carries the current ETag and permissions.
				return retryTunnelRead(ctx, func() (api.MCPServer, error) { return client.GetMCPServerV1(ctx, found[0].ID) })
			}
			return api.MCPServer{}, &api.APIError{Status: http.StatusConflict, Code: "mcp_server_ambiguous", ServerMessage: "More than one MCP server has that name (mcp_server_ambiguous). Use the ID `pb mcp list` shows."}
		}
		if seen[out.NextCursor] {
			break
		}
		seen[out.NextCursor] = true
		cursor = out.NextCursor
	}
	return api.MCPServer{}, api.ErrUnsafeTunnelResponse
}

func mcpListCommand() *cobra.Command {
	command := tunnelCommand("list", "List the MCP servers you can use", cobra.NoArgs, func(command *cobra.Command, _ []string) error {
		max, err := listPagingMax(command)
		if err != nil {
			return err
		}
		cursor, _ := command.Flags().GetString("cursor")
		if len(cursor) > 4096 || strings.ContainsAny(cursor, "\x00\r\n") {
			return localArgumentError("--cursor is invalid")
		}
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		out := api.MCPServerPage{}
		if all, _ := command.Flags().GetBool("all"); all {
			out.Items, out.Total, err = readCursorPages(max, func(limit int, cursor string) ([]api.MCPServer, int, string, error) {
				page, err := retryTunnelRead(ctx, func() (api.MCPServerPage, error) { return client.ListMCPServersV1(ctx, cursor, limit, nil) })
				return page.Items, page.Total, page.NextCursor, err
			})
		} else {
			out, err = retryTunnelRead(ctx, func() (api.MCPServerPage, error) { return client.ListMCPServersV1(ctx, cursor, max, nil) })
		}
		if err != nil {
			return err
		}
		if asJSON, _ := command.Flags().GetBool("json"); asJSON {
			return tunnelOutput(command, out, "")
		}
		table := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "NAME\tMACHINE\tACCESS\tTOOLS\tURL")
		for _, server := range out.Items {
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", server.Name, server.MachineID, server.AccessMode, mcpToolsLabel(server.AllowedTools), server.URL)
		}
		if err := table.Flush(); err != nil {
			return err
		}
		writePageTotal(command.ErrOrStderr(), len(out.Items), out.Total, "MCP servers")
		return writeInventoryContinuation(command, nil, out.NextCursor, max)
	})
	command.Flags().String("cursor", "", "continue a previous page")
	addListPaging(command)
	tunnelJSONFlag(command)
	return command
}

func mcpToolsCommand() *cobra.Command {
	command := tunnelCommand("tools <name|id>", "Show or change the tools agents may call on an MCP server", cobra.ExactArgs(1), func(command *cobra.Command, args []string) error {
		allow, _ := command.Flags().GetStringArray("allow")
		allowAll, _ := command.Flags().GetBool("allow-all")
		if len(allow) > 0 && mcpgate.ValidTools(allow) != nil {
			return localArgumentError(fmt.Sprintf("--allow names are 1-%d printable characters without spaces, at most %d, each once", mcpgate.MaxToolName, mcpgate.MaxTools))
		}
		client, ctx, err := tunnelClient(command)
		if err != nil {
			return err
		}
		server, err := resolveMCPServer(ctx, client, args[0])
		if err != nil {
			return err
		}
		verb := ""
		if len(allow) > 0 || allowAll {
			if !server.CanManage {
				return localArgumentError("you can use this MCP server but not change its tools; ask the person who published it")
			}
			key, err := tunnelKey(ctx)
			if err != nil {
				return err
			}
			if allowAll {
				allow = nil
			}
			if server, err = retryTunnelRead(ctx, func() (api.MCPServer, error) {
				return client.SetMCPAllowedToolsV1(ctx, server.ID, server.ETag, key, allow)
			}); err != nil {
				return err
			}
			verb = "Updated. "
		}
		human := verb + "Agents may call every tool of " + server.Name
		switch {
		case server.AllowedTools != nil && len(server.AllowedTools) == 0:
			human = verb + "Agents may call no tool of " + server.Name
		case server.AllowedTools != nil:
			human = verb + "Agents may call only these tools of " + server.Name + ": " + strings.Join(server.AllowedTools, ", ")
		}
		return tunnelOutput(command, server, human)
	})
	command.Flags().StringArray("allow", nil, "allow only this tool name; repeat for more (replaces the list)")
	command.Flags().Bool("allow-all", false, "allow every tool")
	command.MarkFlagsMutuallyExclusive("allow", "allow-all")
	tunnelJSONFlag(command)
	return command
}
