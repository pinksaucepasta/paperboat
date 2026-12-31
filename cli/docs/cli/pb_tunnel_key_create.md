## pb tunnel key create

Create an access key and show it once

### Synopsis

Create an access key for this tunnel and print it once, with a ready curl line and a webhook link that
carries the key. Copy it now: only a hash is stored. The key works until you delete it.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel key create <tunnel> <name> [flags]
```

### Examples

```
  pb tunnel key create web "deploy hook"
```

### Options

```
  -h, --help   help for create
      --json   print JSON
```

### SEE ALSO

* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

