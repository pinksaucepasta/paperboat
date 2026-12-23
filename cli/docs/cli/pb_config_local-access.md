## pb config local-access

Show the domains of private addresses

### Synopsis

Show the domains this computer uses for private addresses such as https://3000.homelab.<domain>. A workspace adds its own with `pb domain add <domain> --for private`; every computer and phone of the workspace then uses it by itself.

With --json, this command group lists its available commands.

```
pb config local-access [flags]
```

### Options

```
  -h, --help   help for local-access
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

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync
* [pb config local-access show](pb_config_local-access_show.md)	 - Show the domains of private addresses

