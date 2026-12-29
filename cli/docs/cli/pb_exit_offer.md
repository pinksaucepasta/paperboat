## pb exit offer

Offer a machine as an exit node

### Synopsis

Machine managers only. The offer is for the active workspace, or the one --workspace names, and for no other the
machine is in. The machine must be online for the offer to take effect. Who may use it is decided by the exit_node policy action; the machine's owner may always use it.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

