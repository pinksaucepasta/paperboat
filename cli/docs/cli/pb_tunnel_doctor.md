## pb tunnel doctor

Diagnose tunnel health

### Synopsis

Diagnose where a tunnel is failing: placement, the machine's connection, the edge and the
origin. --bundle shows a bounded support bundle for the absolute path you give and writes
nothing; add --write-bundle to write the bundle exactly as shown. --bundle-max-bytes
bounds its size (64KiB to 8MiB, default 2MiB).

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel doctor <tunnel> [flags]
```

### Examples

```
  pb tunnel doctor web
  pb tunnel doctor web --bundle /tmp/bundle.json
  pb tunnel doctor web --bundle /tmp/bundle.json --write-bundle
```

### Options

```
      --bundle string          absolute path for a local support-bundle preview
      --bundle-max-bytes int   maximum bundle bytes (64KiB-8MiB) (default 2097152)
  -h, --help                   help for doctor
      --json                   print canonical JSON
      --write-bundle           write the exact previewed bundle (requires --bundle)
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

