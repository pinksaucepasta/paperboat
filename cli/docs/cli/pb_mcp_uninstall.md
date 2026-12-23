## pb mcp uninstall

Take Paperboat out of AI agents

### Synopsis

Remove the entry pb mcp install added from the settings of one or more AI agents: claude-code, claude-desktop, codex, cursor, vscode, copilot-cli, antigravity, gemini-cli, devin-desktop, zed, opencode, kilo, cline, kiro, junie, goose, amp, warp, droid, grok, qwen-code, kimi-code, auggie, lm-studio, visual-studio. Everything else in the file stays as it is.

JSON output is supported with --json.

```
pb mcp uninstall <agent...> [flags]
```

### Examples

```
  pb mcp uninstall claude-code
  pb mcp uninstall codex cursor --dry-run
```

### Options

```
      --dry-run       show the change without writing it
  -h, --help          help for uninstall
      --json          print JSON
      --name string   name of the entry, to keep several (for example one per --config) (default "paperboat")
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

