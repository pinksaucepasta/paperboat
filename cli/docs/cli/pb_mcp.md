## pb mcp

Publish MCP servers and connect agents to them

### Synopsis

Publish an MCP server (Streamable HTTP) that runs on one of your machines, so agents can use it
without any public port, and connect to the servers published to you. A published server is a tunnel
underneath and counts as one tunnel toward your plan's tunnel limit. Access is private (only you) or
team (the team members given access), never public. pb mcp publish, list, stop and tools manage
servers; pb mcp connect opens one for a local agent.

Agents reach a published server in two ways. An agent on a computer where pb is signed in runs
pb mcp connect: the connection is end-to-end encrypted and peer to peer where possible, and needs no
extra login. A cloud agent uses the server's HTTPS URL and signs in with OAuth; that path ends TLS at
Paperboat's edge, as browser previews do, so it is not end-to-end encrypted.

With --json, this command group lists its available commands.

```
pb mcp [flags]
```

### Examples

```
  pb mcp publish docs --port 3000
  pb mcp list
  pb mcp connect docs
```

### Options

```
  -h, --help   help for mcp
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal
* [pb mcp connect](pb_mcp_connect.md)	 - Open a local URL for an MCP server over end-to-end encrypted access
* [pb mcp list](pb_mcp_list.md)	 - List the MCP servers you can use
* [pb mcp publish](pb_mcp_publish.md)	 - Publish an MCP server on this machine to agents
* [pb mcp stop](pb_mcp_stop.md)	 - Stop publishing an MCP server
* [pb mcp tools](pb_mcp_tools.md)	 - Show or change the tools agents may call on an MCP server

