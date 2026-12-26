## pb port

Set a machine's front desk

### Synopsis

Choose where unnamed addresses of a machine go: its front desk, usually a reverse proxy.
Names for single ports are published as Services with pb service publish <machine> <port> --name <name>;
this group only holds the front-desk setting.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb port [flags]
```

### Options

```
  -h, --help   help for port
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb port front-desk](pb_port_front-desk.md)	 - Show or set where unnamed addresses of a machine go

