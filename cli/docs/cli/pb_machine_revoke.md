## pb machine revoke

Disconnect and revoke a machine

### Synopsis

Disconnect a machine and revoke its enrollment: its credentials lose authority and it
leaves your list. Revoking is not undone; the machine has to be enrolled again.

In a terminal pb asks you to type the machine's name. Pass --yes in scripts; without a terminal
the command needs --yes.

Revoking a phone signs its Paperboat app out and drops the files waiting for it.

Revoking a machine that is already disconnected reports success. If the machine was lost or
compromised, rotate your ENV keys afterwards.

JSON output is supported with --json.

```
pb machine revoke <machine> [flags]
```

### Examples

```
  pb machine revoke old-laptop
  pb machine revoke old-laptop --yes --json
```

### Options

```
  -h, --help   help for revoke
      --json   print JSON
      --yes    do not ask for confirmation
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

