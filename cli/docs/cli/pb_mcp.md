## pb mcp

Let AI agents use Paperboat on this computer

### Synopsis

Serve Paperboat to an AI agent (Claude Code, Codex, Cursor, VS Code and others) as a local MCP server.
The agent uses this computer's pb sign-in, so it can do what you can do with pb and nothing more. Set it up with
pb mcp install; you do not need to run pb mcp yourself.

The agent gets tools to run commands on your machines, read and write files, see and use your terminals, and
look at or change machines, tunnels, temporary tunnels, services, access and teams. Calls that let more people in, or
lose something for good, ask you first in the agent's own window. A client that cannot ask you gets those calls
refused. Running commands, writing files and typing into terminals follow your agent's own approval settings.

In a terminal the agent sees the screen as you do and types only where you could. It never changes the
terminal's size, and People in the console shows it as an AI agent. A terminal it opens stays open for you.
Terminal contents go from the machine to this computer end-to-end encrypted. Values that look like secrets are
hidden from the agent.

The agent also sees what your terminals show: title, folder, running program and how many are attached. pb reads
that from the machine itself, end-to-end encrypted. An agent connected to Paperboat's web address instead gets
only a terminal's name, machine, state and last activity.

--read-only serves only tools that change nothing. --toolsets and --tools serve fewer tools. --tool-search
keeps the list short and lets the agent look tools up, which saves context in clients that load every tool.

--http serves the same tools on a local address instead of standard input and output, for agents that cannot
start a program. It listens on this computer only and every request needs the token pb prints, or the one in
PB_MCP_TOKEN (32 characters or more).

With --json, this command group lists its available commands.

```
pb mcp [flags]
```

### Examples

```
  pb mcp install claude-code
  pb mcp --read-only
  pb mcp --toolsets machines,exec,files
  pb mcp --http 127.0.0.1:7340
```

### Options

```
  -h, --help               help for mcp
      --http string        serve on this local address (such as 127.0.0.1:7340) instead of standard input and output
      --read-only          serve only tools that change nothing
      --tool-search        list only a search tool; the agent looks the others up
      --tools strings      serve only these tools: names or patterns (comma-separated, e.g. exec,tunnel_*)
      --toolsets strings   serve only these areas (comma-separated, e.g. machines,exec,files,tunnels)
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

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb mcp install](pb_mcp_install.md)	 - Connect AI agents to Paperboat
* [pb mcp uninstall](pb_mcp_uninstall.md)	 - Take Paperboat out of AI agents

