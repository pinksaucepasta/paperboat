## pb tunnel policy list

List on-demand port policies (their IDs and generations)

### Synopsis

List your on-demand port policies with their IDs, targets, generations and expiry. Expired
ones are included. Use it to find the ID of a policy you no longer remember.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel policy list [flags]
```

### Examples

```
  pb tunnel policy list
  pb tunnel policy list --json
```

### Options

```
  -h, --help   help for list
      --json   print canonical JSON
```

### SEE ALSO

* [pb tunnel policy](pb_tunnel_policy.md)	 - Manage permission to activate a private port on demand

