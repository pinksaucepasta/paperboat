## pb mcp list

List the MCP servers you can use

### Synopsis

List the MCP servers you can use: those you published and those published to you through a team.
Each row shows the name, the machine it runs on, the access mode, its tool allowlist (all, or how many
tools are allowed) and the HTTPS URL a cloud agent uses. That URL ends TLS at Paperboat's edge and
needs OAuth; local agents use pb mcp connect instead. --limit sets the page size, --cursor continues a
page and --all lists every server.

JSON output is supported with --json.

```
pb mcp list [flags]
```

### Examples

```
  pb mcp list
  pb mcp list --all --json
```

### Options

```
      --all             show every item, up to 10000
      --cursor string   continue a previous page
  -h, --help            help for list
      --json            print canonical JSON
      --limit int       show at most this many items (1-200) (default 50)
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

