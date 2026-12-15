## pb mcp tools

Show or change the tools agents may call on an MCP server

### Synopsis

Show or change which tools agents may call on an MCP server, selected by name or ID. With no flag
the command shows the allowlist. --allow replaces it with exactly the tools named (repeat it for more);
--allow-all lets every tool through. The machine that runs the server enforces the list, so a change
applies to every agent, local or cloud. Only someone who may manage the server can change it.

JSON output is supported with --json.

```
pb mcp tools <name|id> [flags]
```

### Examples

```
  pb mcp tools docs
  pb mcp tools docs --allow search --allow fetch
  pb mcp tools docs --allow-all --json
```

### Options

```
      --allow stringArray   allow only this tool name; repeat for more (replaces the list)
      --allow-all           allow every tool
  -h, --help                help for tools
      --json                print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb mcp](pb_mcp.md)	 - Publish MCP servers and connect agents to them

