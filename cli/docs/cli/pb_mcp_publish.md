## pb mcp publish

Publish an MCP server on this machine to agents

### Synopsis

Publish the MCP server that listens on this machine. The machine must be enrolled first (pb
pair). Give the server a name of 1 to 63 letters, digits, ".", "_" or "-", and its origin with --port
(a local TCP port) or --from (an origin URL: http, https, h2c or unix). --path is the server's
Streamable HTTP endpoint on that origin (default /mcp).

Access is private by default: only you. --team lets the members of the workspace's team you give
access use it. There is no public option. By default agents may call every tool; repeat --allow-tool
to allow only those tools. This machine checks every tools/call against the list before the server
sees it, and audits each one with who called, which server and tool, and whether it was allowed or
refused (never the arguments or the result).

Agents reach a published server in two ways. An agent on a computer where pb is signed in runs
pb mcp connect: the connection is end-to-end encrypted and peer to peer where possible, and needs no
extra login. A cloud agent uses the server's HTTPS URL and signs in with OAuth; that path ends TLS at
Paperboat's edge, as browser previews do, so it is not end-to-end encrypted.

A change returns once the request is accepted, and the tunnel may still be connecting. Pass
--wait to wait (at most --timeout, default 2m, 1s to 10m) until it finishes, or check pb tunnel
status.

JSON output is supported with --json.

```
pb mcp publish <name> [flags]
```

### Examples

```
  pb mcp publish docs --port 3000
  pb mcp publish docs --port 3000 --path /mcp --team
  pb mcp publish db-tools --from http://127.0.0.1:8808 --allow-tool query --allow-tool schema --json
```

### Options

```
      --allow-tool stringArray   allow only this tool name; repeat for more (default: every tool)
      --from string              origin URL: http, https, h2c or unix (instead of --port)
  -h, --help                     help for publish
      --json                     print canonical JSON
      --path string              the server's Streamable HTTP path (default "/mcp")
      --port int                 local TCP port the MCP server listens on (or use --from)
      --team                     let the workspace's team members you give access use it (default: only you)
      --timeout duration         maximum time to wait for operation completion (default 2m0s)
      --wait                     wait for the operation to reach a terminal state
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

