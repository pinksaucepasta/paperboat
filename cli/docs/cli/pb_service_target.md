## pb service target

Change the address of a published host

### Synopsis

Point a published host at another IP address or DNS name on its machine's network.
<service> is <name>.<machine> or its id. Its name, its 127.100.128.x address, who may
reach it and the ports you added stay; the other ports are found again.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service target <service> <ip|host> [flags]
```

### Examples

```
  pb service target nas.homelab 192.168.1.40
```

### Options

```
  -h, --help   help for target
      --json   print JSON
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

