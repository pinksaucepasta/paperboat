## pb service ports

Add or remove the ports of a published LAN service

### Synopsis

A published host's address listens on the ports the service lists: the ones you gave, the ones
found on the host when it was published, and the ones it announced. Add the port an app uses with
pb service ports add; remove one with pb service ports remove. Access rules decide who may connect.
<service> is <name>.<machine> or its id.

With --json, this command group lists its available commands.

```
pb service ports [flags]
```

### Options

```
  -h, --help   help for ports
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services, or take this machine online or offline and show the Paperboat service's state
* [pb service ports add](pb_service_ports_add.md)	 - Make a published service open these ports
* [pb service ports remove](pb_service_ports_remove.md)	 - Stop a published service opening these ports

