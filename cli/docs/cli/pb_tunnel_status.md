## pb tunnel status

Show tunnel health

### Synopsis

Show current health for one tunnel, by ID or name. A route that is configured is not
necessarily ready to serve. --watch keeps refreshing every --interval (250ms to 1m, default 1s)
until interrupted.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel status <tunnel> [flags]
```

### Examples

```
  pb tunnel status web
  pb tunnel status web --watch --interval 5s
  pb tunnel status web --json
```

### Options

```
  -h, --help                help for status
      --interval duration   watch polling interval (250ms-1m) (default 1s)
      --json                print canonical JSON
      --watch               watch for health changes
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

