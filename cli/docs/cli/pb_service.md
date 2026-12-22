## pb service

Publish Services: names for ports and LAN hosts of a machine

### Synopsis

Publish Services: names for ports and LAN hosts of a machine

Publish and manage Services: names for ports and LAN hosts of a machine. Use publish, ls, rename and unpublish; ports adds or removes ports, and hosts lists what a published network contains.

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
* [pb service unpublish](pb_service_unpublish.md)	 - Remove a published service

