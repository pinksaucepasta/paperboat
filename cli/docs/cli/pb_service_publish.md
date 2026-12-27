## pb service publish

Publish a port, a host or a subnet through a machine

### Synopsis

Publish something a machine can reach, so you can use it from your other machines.

A port number names one of the machine's own ports (--name is required). An IP address or a
DNS name publishes one host on the machine's network. A subnet such as 192.168.1.0/24 publishes
every host in it: pb scans it, and each host gets its own address when it is found or first used.

Every published host gets a 127.100.128.x address that works in every app on your computers:
browsers, ssh, databases. pb prints it with ready commands for the ports it finds; add a port
with --ports or pb service ports add. A host also has the name <name>.<domain> for browsers
(https) and ssh, or <name>.<machine>.<domain> with --scope machine. In a team only admins can
set the short name; for others the default is the name under the machine.

With --on, the port is an app's on another device: a host you published on this machine, by its
name, or a host in a subnet you published, by its address. Only that port opens, in a browser, at
<name>.<host>.<domain>, or at <name>.<domain> with --scope top-level. It ends when the host or
subnet it is on is unpublished.

Only you can reach a new service until an access rule allows others. pb discover lists the hosts
a machine sees.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb service publish <machine> <port|ip|host|subnet> [flags]
```

### Examples

```
  pb service publish homelab 3000 --name app
  pb service publish homelab 8000 --name coolify --on nas
  pb service publish homelab 192.168.1.20 --name nas --ports 22,80,443
  pb service publish homelab 192.168.1.20 --name nas --scope machine
  pb service publish homelab 192.168.1.0/24
```

### Options

```
  -h, --help           help for publish
      --json           print JSON
      --name string    the service name (a DNS label)
      --on string      for a port: the published host it is on, or the address of a host in a published subnet
      --ports string   ports of a LAN service, such as 22,80,8000-8100,53/udp; common ports found on the host are added
      --scope string   the address to show: machine (<name>.<machine>, a port's default), top-level (<name> alone, a host's default) or, for a port, all-machines; <name>.<machine> always works
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine

