## pb mcp

Serve Paperboat to AI agents as a local MCP server (stdio)

### Synopsis

Run a Model Context Protocol server on this process's standard input and output, so an AI agent
(Claude Code, Cursor, Claude Desktop, ...) can use Paperboat with this machine's pb login. Each tool is one pb
command run with --json.

By default only tools that change nothing are served. --allow-write adds tools that change Paperboat
records (rename, pause, availability). --allow-destructive adds tools that delete or overwrite, run a
program, send local files, expose something publicly or invite a person; each of their calls asks you to
approve it in your MCP client first, and the agent cannot approve it. A client that cannot ask you
(no MCP elicitation) gets those calls refused. --read-only wins over both.

--toolsets and --tools narrow the tools further: toolsets by area (machines, tunnels, ...), tools by name or
glob (tunnel_*).

pb mcp serves more tools than the hosted Paperboat MCP server: exec, file send and anything that needs this
machine's runtime or the peer network run only here. Nothing but MCP messages is written to standard output.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb mcp [flags]
```

### Examples

```
  pb mcp
  pb mcp --allow-write --toolsets machines,tunnels
  pb mcp --allow-destructive --tools 'exec,machine_*'
  pb --config ~/.config/pb-work.json mcp
```

### Options

```
      --allow-destructive   also serve tools that delete, overwrite, run programs, send files or expose things publicly; each call asks you first (implies --allow-write)
      --allow-write         also serve tools that change Paperboat records without deleting or exposing anything
  -h, --help                help for mcp
      --read-only           serve only the tools that change nothing (wins over --allow-write and --allow-destructive)
      --tools strings       serve only these tools: names or globs (comma-separated, e.g. exec,tunnel_*)
      --toolsets strings    serve only these toolsets (comma-separated, e.g. machines,tunnels)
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

