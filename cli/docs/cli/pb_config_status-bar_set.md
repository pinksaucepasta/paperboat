## pb config status-bar set

Set a status-bar preference

### Synopsis

Set one status-bar preference by key and value. Preview the result before using it in a full-screen terminal application. privacy true hides machine and session names (terminal title too), credits and storage, for example while you share your screen.

The status bar is rendered by the interactive terminal client. Preferences affect local presentation and do not change remote sessions. Use preview to inspect the result before relying on a theme or width setting.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config status-bar set <key> <value> [flags]
```

### Examples

```
  pb config status-bar set mode auto
  pb config status-bar set theme dark
```

### Options

```
  -h, --help   help for set
      --json   print JSON
```

### SEE ALSO

* [pb config status-bar](pb_config_status-bar.md)	 - Configure the interactive terminal status bar

