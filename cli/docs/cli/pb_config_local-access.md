## pb config local-access

Show the domains of private addresses

### Synopsis

Show the domains this computer uses for private addresses such as https://3000.homelab.<domain>. A workspace adds its own with `pb domain add <domain> --for private`; every computer and app machine of the workspace then uses it by itself.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config local-access [flags]
```

### Options

```
  -h, --help   help for local-access
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync
* [pb config local-access show](pb_config_local-access_show.md)	 - Show the domains of private addresses

