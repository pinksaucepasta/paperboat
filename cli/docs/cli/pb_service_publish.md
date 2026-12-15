## pb service publish

Publish a port, a LAN host or a LAN network of a machine

### Synopsis

Publish a name on a machine. A port number names one of the machine's own ports
(--name is required). An IP address or a DNS name publishes a host the machine can reach on
its LAN; a network such as 192.168.1.0/24 publishes the whole range. A LAN service has a
list of ports: the ones you give with --ports, plus the ones found on the host when you publish
(the machine tries a short list of common ports on that one host) and the ones the device
announced. Add or remove ports later with pb service ports. --scope applies to port services
only. Without --name a LAN service is named after what the device announced, else
host-<last octet> or net-<a>-<b>-<c>-<d>-<length>. The service is reachable only by you until
a policy rule allows others. pb discover lists the devices a machine can see and prints a ready
pb service publish command for each.

JSON output is supported with --json.

```
pb service publish <machine> <port|ip|host|cidr> [flags]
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

