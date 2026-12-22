## pb service

Publish Services, or take this machine online or offline and show the Paperboat service's state

### Synopsis

Publish and manage Services (names for ports and LAN hosts of a machine) with publish, ls, rename and unpublish. start, stop, restart and status ask the Paperboat service (paperboatd) to take this machine online or offline, restart its host, or report its state. These are administrator commands: the computer's Paperboat user runs them directly, and an administrator runs them with sudo (or from an administrator terminal on Windows), as itself. Other accounts can only read the status.

With --json, this command group lists its available commands.

```
pb service [flags]
```

### Options

```
  -h, --help   help for service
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

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb service hosts](pb_service_hosts.md)	 - Show the hosts of a published subnet and their addresses
* [pb service ls](pb_service_ls.md)	 - List published services
* [pb service ports](pb_service_ports.md)	 - Add or remove the ports of a published LAN service
* [pb service publish](pb_service_publish.md)	 - Publish a port, a host or a subnet through a machine
* [pb service rename](pb_service_rename.md)	 - Rename a published service
* [pb service restart](pb_service_restart.md)	 - Restart Paperboat's connection and terminals host on this machine
* [pb service start](pb_service_start.md)	 - Bring this machine online (undoes pb service stop)
* [pb service status](pb_service_status.md)	 - Show whether Paperboat is running and online on this machine
* [pb service stop](pb_service_stop.md)	 - Take this machine offline until pb service start; the service keeps running
* [pb service unpublish](pb_service_unpublish.md)	 - Remove a published service

