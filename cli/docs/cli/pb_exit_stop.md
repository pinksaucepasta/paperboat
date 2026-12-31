## pb exit stop

Stop offering a machine as an exit node

### Synopsis

Machine managers only. Withdraw the machine's offer as an exit node in the active workspace, or the one --workspace names: what the people using it as
their exit node send through it is blocked at once, until they run pb exit off. The machine itself is not touched, and you can offer it again later.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb exit stop <machine> [flags]
```

### Examples

```
  pb exit stop homelab
```

### Options

```
  -h, --help   help for stop
      --json   print JSON
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

