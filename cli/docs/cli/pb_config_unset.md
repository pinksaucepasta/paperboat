## pb config unset

Put a configuration value back to its default

### Synopsis

Put one key of pb config set back to its default: server, ssh-target-port, telemetry, agent-skill or route. Unsetting server does not revoke the current account session.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

