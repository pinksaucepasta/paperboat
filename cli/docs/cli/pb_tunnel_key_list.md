## pb tunnel key list

List access keys

### Synopsis

List the access keys of this tunnel: their name, ID, when they were made and when they were last
used. The keys themselves are never shown again; if one is lost, delete it and create another.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel key list <tunnel> [flags]
```

### Examples

```
  pb tunnel key list web
```

### Options

```
  -h, --help   help for list
      --json   print JSON
```

### SEE ALSO

* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

