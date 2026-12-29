## pb service rename

Rename a published service

### Synopsis

Give a published service a new name. <service> is its name in pb service ls, or its id. The
old address stops working at once and the new one takes its place; who may reach the
service does not change.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service rename <service> <new-name> [flags]
```

### Examples

```
  pb service rename nas.homelab files
```

### Options

```
  -h, --help   help for rename
      --json   print JSON
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

