## pb service unpublish

Remove a published service

### Synopsis

Remove a published service. <service> is its name in pb service ls, or its id. Its address
stops working for everyone at once; the port, host or network itself is not touched,
and you can publish it again.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service unpublish <service> [flags]
```

### Examples

```
  pb service unpublish nas.homelab
```

### Options

```
  -h, --help   help for unpublish
      --json   print JSON
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

