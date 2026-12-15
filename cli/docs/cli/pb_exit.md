## pb exit

Offer a machine as an exit node and choose one to use

### Synopsis

An exit node is a machine whose network other people's browsers and proxy-aware apps
can leave through. Machine managers offer a machine; the policy action exit_node says who
may use it (by default only the machine's owner). It applies to browsers and apps that use
the Paperboat proxy; it is not a VPN and does not carry all of this computer's traffic.

With --json, this command group lists its available commands.

```
pb exit [flags]
```

### Options

```
  -h, --help   help for exit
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
* [pb exit offer](pb_exit_offer.md)	 - Offer a machine as an exit node
* [pb exit stop](pb_exit_stop.md)	 - Stop offering a machine as an exit node

