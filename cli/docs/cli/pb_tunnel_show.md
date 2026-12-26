## pb tunnel show

Show a tunnel

### Synopsis

Show one tunnel's identity, address, access mode and desired state. Name it by ID or
exact name; if a name is ambiguous, retry with the tunnel's ID. --json prints the whole
resource. For current health use pb tunnel status; for history use pb tunnel logs.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel show <tunnel> [flags]
```

### Examples

```
  pb tunnel show web
  pb tunnel show tunnel_abc123 --json
```

### Options

```
  -h, --help   help for show
      --json   print canonical JSON
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

