## pb config unset

Put a configuration value back to its default

### Synopsis

Put a configuration value back to its default

Put one key of pb config set back to its default: server, ssh-target-port, telemetry, agent-skill or route. Unsetting server does not revoke the current account session.

Configuration commands distinguish local CLI settings from synchronized repository content. Inspect current state before changing it; synchronization reports conflicts instead of silently overwriting one side. The --json option provides structured output for scripts where supported.

JSON output is supported with --json.

```
pb config unset <key> [flags]
```

### Examples

```
  pb config unset route
  pb config unset telemetry --json
```

### Options

```
  -h, --help   help for unset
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

