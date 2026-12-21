## pb exit

Send browser traffic through one of your machines

### Synopsis

Use a machine as an exit node: browsers and proxy-aware apps on this computer then reach
the internet through that machine, through Paperboat's local proxy. Other apps keep using
your own network, and this is not a kill switch: when the exit node is offline nothing goes
through it. Machine managers offer a machine; the policy action exit_node decides who may
use it (its owner always may).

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
* [pb exit off](pb_exit_off.md)	 - Stop sending browser traffic through an exit node
* [pb exit status](pb_exit_status.md)	 - Show whether traffic goes through an exit node
* [pb exit use](pb_exit_use.md)	 - Send browser traffic through a machine

