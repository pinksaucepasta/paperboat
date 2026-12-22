## pb machine availability

Set machine sleep availability

### Synopsis

Choose whether a machine may sleep. --mode allow-sleep lets it sleep when idle; --mode
keep-awake keeps it available while idle, which can raise battery use and heat and keep a laptop
awake with the lid closed, so pb prints a one-line note when you choose it.


The setting is saved first. The command then waits up to 5 seconds for the machine to report
that it applied it and says either "applied" or "saved; application is pending" (for example
while the machine is offline).

JSON output is supported with --json.

```
pb machine availability <machine> [flags]
```

### Examples

```
  pb machine availability db --mode keep-awake
  pb machine availability db --mode allow-sleep
```

### Options

```
  -h, --help          help for availability
      --json          print JSON
      --mode string   availability mode: allow-sleep or keep-awake
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb machine](pb_machine.md)	 - List, add, rename and remove machines

