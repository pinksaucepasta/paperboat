## pb service ports remove

Stop a published service opening these ports

### Synopsis

Stop a published service opening these ports. Ports are numbers from 1 to 65535, with /udp for a UDP port; the service keeps its other ports. <service> is its name in pb service ls, or its id, and it must be a LAN host or network service.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service ports remove <service> <port>... [flags]
```

### Examples

```
  pb service ports remove nas.homelab 5000 53/udp
```

### Options

```
  -h, --help   help for remove
      --json   print JSON
```

### SEE ALSO

* [pb service ports](pb_service_ports.md)	 - Add or remove the ports of a published LAN service

