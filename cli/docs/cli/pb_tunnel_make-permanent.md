## pb tunnel make-permanent

Keep a temporary tunnel: same link, no time limit

### Synopsis

Take the time limit off a running temporary tunnel. The link stays the same, and so do who can
open it, the people you allowed, its IP rules, custom domains and team sharing; it keeps working after
a restart. --name names the tunnel (1 to 63 letters, digits, ".",
"_" or "-"); without it the tunnel is named after the first part of the address. A shared file cannot be made permanent.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel make-permanent <tunnel> [flags]
```

### Examples

```
  pb tunnel make-permanent tunnel_abc123
  pb tunnel make-permanent tunnel_abc123 --name web --json
```

### Options

```
  -h, --help          help for make-permanent
      --json          print the tunnel it became as JSON
      --name string   name of the tunnel it becomes (default: the first part of its address)
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

