## pb exit stop

Stop offering a machine as an exit node

### Synopsis

Machine managers only. Withdraw the machine's offer as an exit node: what the people using it as
their exit node send through it is blocked at once, until they run pb exit off. The machine itself is not touched, and you can offer it again later.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

