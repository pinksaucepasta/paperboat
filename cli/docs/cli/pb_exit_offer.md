## pb exit offer

Offer a machine as an exit node

### Synopsis

Machine managers only. The machine must be online for the offer to take effect. Who may use it is decided by the exit_node policy action; the machine's owner may always use it.

JSON output is supported with --json.

```
pb exit offer <machine> [flags]
```

### Examples

```
  pb exit offer homelab
```

### Options

```
  -h, --help   help for offer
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

* [pb exit](pb_exit.md)	 - Offer a machine as an exit node and choose one to use

