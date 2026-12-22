## pb service hosts

Show the hosts of a published subnet and their addresses

### Synopsis

List the hosts of a published subnet with the 127.100.128.x address each one has on your
computers. Hosts appear when the machine finds them or when someone first uses them. Name an IP
address in the subnet to give that host an address now. <subnet> is <name>.<machine> or its id.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services, or take this machine online or offline and show the Paperboat service's state

