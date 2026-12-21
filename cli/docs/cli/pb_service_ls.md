## pb service ls

List published services

### Synopsis

List the services you may see: the ports and LAN hosts and networks published on
your machines, with the local 127.100.128.x address of each LAN host and whether you can
reach it. Say a machine to list only its services.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services, or take this machine online or offline and show the Paperboat service's state

