## pb service ls

List published services

### Synopsis

List published services with the address to use: a 127.100.128.x address for a host, which works
in every app on this computer, or a browser address for a port. Name a machine to list only its
services; pb service hosts lists a subnet's hosts.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service ls [machine] [flags]
```

### Examples

```
  pb service ls
  pb service ls homelab --json
```

### Options

```
  -h, --help   help for ls
      --json   print JSON
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

