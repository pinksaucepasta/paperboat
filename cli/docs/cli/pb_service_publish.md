## pb service publish

Publish a port, a host or a subnet through a machine

### Synopsis

Publish something a machine can reach, so you can use it from your other machines.

A port number names one of the machine's own ports (--name is required). An IP address or a
DNS name publishes one host on the machine's network. A subnet such as 192.168.1.0/24 publishes
every host in it: pb scans it, and each host gets its own address when it is found or first used.

Every published host gets a 127.100.128.x address that works in every app on your computers:
browsers, ssh, databases. pb prints it with ready commands for the ports it finds; add a port
with --ports or pb service ports add. A host also has the name <name>.<machine>.<domain> for
browsers (https) and ssh.

Only you can reach a new service until an access rule allows others. pb discover lists the hosts
a machine sees.

JSON output is supported with --json.

```
pb service publish <machine> <port|ip|host|subnet> [flags]
```

### Examples

```
  pb service publish homelab 3000 --name app
  pb service publish homelab 192.168.1.20 --name nas --ports 22,80,443
  pb service publish homelab 192.168.1.0/24
```

### Options

```
  -h, --help           help for publish
      --json           print JSON
      --name string    the service name (a DNS label)
      --ports string   ports of a LAN service, such as 22,80,8000-8100; common ports found on the host are added
      --scope string   port services only: machine, all-machines or top-level (default "machine")
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services, or take this machine online or offline and show the Paperboat service's state

