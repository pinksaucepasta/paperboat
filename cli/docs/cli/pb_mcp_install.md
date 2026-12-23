## pb mcp install

Connect AI agents to Paperboat

### Synopsis

Add Paperboat to the settings of one or more AI agents: claude-code, claude-desktop, codex, cursor, vscode, copilot-cli, antigravity, gemini-cli, devin-desktop, zed, opencode, kilo, cline, kiro, junie, goose, amp, warp, droid, grok, qwen-code, kimi-code, auggie, lm-studio, visual-studio.

The change is one entry named "paperboat". Everything else in the file stays as it is, comments included, and a file pb
cannot edit safely is left alone. Running it again is safe. --dry-run shows the change and writes nothing;
pb mcp uninstall takes the entry out again.

The agent starts pb mcp on this computer and uses your pb sign-in. With --hosted it connects to Paperboat's server
instead and you sign in once in the browser: that works for agents that do not run on this computer, but has no
tools to run commands or read files. --read-only, --toolsets, --tools and --tool-search limit what the agent gets
(see pb mcp --help).

JSON output is supported with --json.

```
pb mcp install <agent...> [flags]
```

### Examples

```
  pb mcp install claude-code
  pb mcp install codex cursor --read-only
  pb mcp install vscode --toolsets machines,exec,files
  pb mcp install claude-code --hosted
  pb mcp install zed --dry-run
```

### Options

```
      --dry-run            show the change without writing it
  -h, --help               help for install
      --hosted             connect to Paperboat's server instead of running pb mcp here
      --json               print JSON
      --name string        name of the entry, to keep several (for example one per --config) (default "paperboat")
      --read-only          serve only tools that change nothing
      --tool-search        list only a search tool; the agent looks the others up
      --tools strings      serve only these tools: names or patterns (comma-separated, e.g. exec,tunnel_*)
      --toolsets strings   serve only these areas (comma-separated, e.g. machines,exec,files,tunnels)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb mcp](pb_mcp.md)	 - Let AI agents use Paperboat on this computer

