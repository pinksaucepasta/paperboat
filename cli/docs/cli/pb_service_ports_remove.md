## pb service ports remove

Stop a published service opening these ports

### Synopsis

Stop a published service opening these ports. Ports are numbers from 1 to 65535, with /udp for a UDP port; the service keeps its other ports. <service> is <name>.<machine> or its id, and it must be a LAN host or network service.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service ports](pb_service_ports.md)	 - Add or remove the ports of a published LAN service

