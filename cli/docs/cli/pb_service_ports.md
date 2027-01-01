## pb service ports

Add or remove the ports of a published LAN service

### Synopsis

A published host's address listens on the ports the service lists: the ones you gave, the ones
found on the host when it was published, and the ones it announced. Add the port an app uses with
pb service ports add; remove one with pb service ports remove. Access rules decide who may connect.
<service> is its name in pb service ls, or its id.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service ports [flags]
```

### Options

```
  -h, --help   help for ports
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine
* [pb service ports add](pb_service_ports_add.md)	 - Make a published service open these ports
* [pb service ports remove](pb_service_ports_remove.md)	 - Stop a published service opening these ports

