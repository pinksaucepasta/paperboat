## pb machine revoke

Disconnect and revoke a machine

### Synopsis

Disconnect a machine and revoke its enrollment: its credentials lose authority and it
leaves your list. Revoking is not undone; the machine has to be enrolled again.

In a terminal pb asks you to type the machine's name. Pass --yes in scripts; without a terminal
the command needs --yes.

Revoking an app machine signs its Paperboat app out and drops the files waiting for it.

Revoking a machine that is already disconnected reports success. If the machine was lost or
compromised, rotate your ENV keys afterwards.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb machine](pb_machine.md)	 - List, add, rename and remove machines

