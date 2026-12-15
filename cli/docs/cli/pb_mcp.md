## pb mcp

Serve Paperboat to AI agents as a local MCP server (stdio)

### Synopsis

Run a Model Context Protocol server on this process's standard input and output, so an AI agent
(Claude Code, Cursor, Claude Desktop, ...) can use Paperboat: list machines, run commands, send files and manage
previews, tunnels, teams and ENV names. Each tool is one pb command run with --json on this machine's pb login.

Add it to your agent as a stdio server with command "pb" and arguments ["mcp"]. For Claude Code:

  claude mcp add paperboat -- pb mcp

Tools that delete or revoke something are marked destructive: the agent asks you before it runs them and passes
--yes itself once you approve. --read-only serves only the tools that change nothing.

pb mcp serves more tools than the hosted Paperboat MCP server: exec, file send and anything that needs this
machine's runtime or the peer network run only here. Nothing but MCP messages is written to standard output.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb mcp [flags]
```

### Examples

```
  pb mcp
  pb mcp --read-only
  pb --config ~/.config/pb-work.json mcp
```

### Options

```
  -h, --help        help for mcp
      --read-only   serve only the tools that change nothing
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

