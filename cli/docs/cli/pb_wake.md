## pb wake

Wake a published LAN host with Wake-on-LAN

### Synopsis

Ask the machine that published a LAN host to send it a Wake-on-LAN magic packet. The
machine must be online on the same network as the host, and the host's MAC address must
be known: it is recorded when you publish a host that pb discover has seen. <service> is
<name>.<machine> or its id.

JSON output is supported with --json.

```
pb wake <service> [flags]
```

### Examples

```
  pb wake nas.homelab
```

### Options

```
  -h, --help   help for wake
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

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

