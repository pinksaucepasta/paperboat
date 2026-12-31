## pb config status-bar preview

Preview the configured status bar

### Synopsis

Render the current status bar at the requested width without opening a remote session. Use it to check truncation and theme choices before connecting.

The status bar is rendered by the interactive terminal client. Preferences affect local presentation and do not change remote sessions. Use preview to inspect the result before relying on a theme or width setting.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config status-bar preview [flags]
```

### Options

```
  -h, --help        help for preview
      --width int   preview width (20-500 columns)
```

### SEE ALSO

* [pb config status-bar](pb_config_status-bar.md)	 - Configure the interactive terminal status bar

