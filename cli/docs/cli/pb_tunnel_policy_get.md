## pb tunnel policy get

Show an on-demand port policy

### Synopsis

Show one on-demand port policy: its target, access mode, state, ID and generation. Use the ID
and generation to update it with pb tunnel policy allow or end it with pb tunnel policy revoke.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel policy get <policy> [flags]
```

### Examples

```
  pb tunnel policy get pol_abc
  pb tunnel policy get pol_abc --json
```

### Options

```
  -h, --help   help for get
      --json   print canonical JSON
```

### SEE ALSO

* [pb tunnel policy](pb_tunnel_policy.md)	 - Manage permission to activate a private port on demand

