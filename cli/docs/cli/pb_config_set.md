## pb config set

Set a local configuration value

### Synopsis

Set one local configuration key of this CLI installation. The keys are server (the
Paperboat server URL: absolute http or https, without credentials, query or fragment),
ssh-target-port (1-65535, the port registered for this machine's managed SSH target),
agent-skill (on or off; on by default) and telemetry (on, off or default; on in release builds). Telemetry sends crash reports and anonymous
failure counts (fixed failure codes per release and OS; never your email, machine names, paths,
addresses or content) so failures are fixed without you reporting them. Off sends nothing, for this
CLI and the running daemon at once, without a restart (its other service processes within 30 s; they
drop what they had queued, and turning it back on resumes); local logs keep working and support is best-effort.
PB_TELEMETRY=0 (or the older PB_SENTRY_ENABLED=false) does the same for one process; the
environment wins over the config (PB_TELEMETRY first). route names the server route requests take (default).
pb status and pb doctor show the current choice. Check the effective value afterwards with pb config show; pb config unset
<key> puts any of these back to its default.

pb keeps a skill for AI agents (Claude Code, Codex, Cursor and others) in ~/.agents/skills/paperboat, and in
the folders of Claude Code, Antigravity and Kiro when they are used here. It teaches them to use pb and gives them no
access of its own. agent-skill off removes it and keeps it away. A copy you changed is yours: pb neither updates nor removes it.

JSON output is supported with --json.

```
pb config set <key> <value> [flags]
```

### Examples

```
  pb config set server https://api.example.test
  pb config set ssh-target-port 2222
  pb config set telemetry off
  pb config set agent-skill off
  pb config set server https://api.example.test --json
```

### Options

```
  -h, --help   help for set
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

