## pb mcp stop

Stop publishing an MCP server

### Synopsis

Stop publishing an MCP server, selected by name or ID. Agents lose access at once and the tunnel
underneath is deleted, which frees its place in your plan's tunnel limit. The server on your machine
keeps running. Only someone who may manage the server can stop it.

Asks before changing anything (y/N). Pass --yes to skip the question; without a terminal
the command needs --yes.

A change returns once the request is accepted, and the tunnel may still be connecting. Pass
--wait to wait (at most --timeout, default 2m, 1s to 10m) until it finishes, or check pb tunnel
status.

JSON output is supported with --json.

```
pb mcp stop <name|id> [flags]
```

### Examples

```
  pb mcp stop docs
  pb mcp stop docs --yes --json
```

### Options

```
  -h, --help               help for stop
      --json               print canonical JSON
      --timeout duration   maximum time to wait for operation completion (default 2m0s)
      --wait               wait for the operation to reach a terminal state
      --yes                do not ask for confirmation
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

