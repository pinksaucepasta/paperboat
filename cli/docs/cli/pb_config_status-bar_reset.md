## pb config status-bar reset

Restore status-bar defaults

### Synopsis

Restore the built-in status-bar preferences. This only changes local presentation and leaves account, terminal sessions, and remote configuration intact.

The status bar is rendered by the interactive terminal client. Preferences affect local presentation and do not change remote sessions. Use preview to inspect the result before relying on a theme or width setting.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config status-bar reset [flags]
```

### Options

```
  -h, --help   help for reset
      --json   print JSON
```

### SEE ALSO

* [pb config status-bar](pb_config_status-bar.md)	 - Configure the interactive terminal status bar

