## pb mcp connect

Open a local URL for an MCP server over end-to-end encrypted access

### Synopsis

Open a local URL for an MCP server, selected by name or ID, and keep it open until Ctrl-C (exit
status 130). Point your agent's MCP client at the URL the command prints. The connection runs over the
end-to-end encrypted peer network with this computer's pb sign-in, so the agent needs no other login;
the server's tool allowlist and audit still apply. This is the local way in: it never goes through
Paperboat's edge.

--listen is an IP address with an optional port; the default 127.0.0.1:0 picks a free loopback port.
0.0.0.0 or a LAN address opens the URL to your network (with a warning). The machine that runs the
server must be online, and for a team machine you need its private_access grant.

JSON output is supported with --json.

```
pb mcp connect <name|id> [flags]
```

### Examples

```
  pb mcp connect docs
  pb mcp connect docs --listen 127.0.0.1:8808
  pb mcp connect docs --json
```

### Options

```
  -h, --help            help for connect
      --json            print canonical JSON
      --listen string   IP address and port to listen on (default: loopback, a free port); 0.0.0.0 opens it to your network (default "127.0.0.1:0")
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

