## pb exit

Send browser traffic through one of your machines

### Synopsis

Use a machine as an exit node: web browsing and apps that use the system proxy on this
computer then reach the internet through that machine. Other apps keep using your own
network; one that supports a SOCKS5 proxy can use the address pb exit status prints. While
the exit node is offline, what goes to it is blocked, not sent directly. Stopping Paperboat puts
the system proxy back, and browsers use your own network until it runs again. Machine managers
offer a machine; the policy action exit_node decides who may use it (its owner always may).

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

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb exit off](pb_exit_off.md)	 - Stop sending browser traffic through an exit node
* [pb exit offer](pb_exit_offer.md)	 - Offer a machine as an exit node
* [pb exit status](pb_exit_status.md)	 - Show whether traffic goes through an exit node
* [pb exit stop](pb_exit_stop.md)	 - Stop offering a machine as an exit node
* [pb exit use](pb_exit_use.md)	 - Send browser traffic through a machine

