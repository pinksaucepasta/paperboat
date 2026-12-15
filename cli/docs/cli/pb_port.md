## pb port

Set a machine's front desk

### Synopsis

Choose where unnamed addresses of a machine go: its front desk, usually a reverse proxy.
Names for single ports are published as Services with pb service publish <machine> <port> --name <name>;
this group only holds the front-desk setting.

With --json, this command group lists its available commands.

```
pb port [flags]
```

### Options

```
  -h, --help   help for port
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

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal
* [pb port front-desk](pb_port_front-desk.md)	 - Show or set where unnamed addresses of a machine go

