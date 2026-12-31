## pb service hosts

Show the hosts of a published subnet and their addresses

### Synopsis

List the hosts of a published subnet with the 127.100.128.x address each one has on your
computers. Hosts appear when the machine finds them or when someone first uses them. Name an IP
address in the subnet to give that host an address now. <subnet> is <name>.<machine> or its id.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service hosts <subnet> [ip] [flags]
```

### Examples

```
  pb service hosts office.homelab
  pb service hosts office.homelab 192.168.1.50
```

### Options

```
  -h, --help   help for hosts
      --json   print JSON
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

