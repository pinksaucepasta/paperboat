## pb send destination set

Set the default transfer destination

### Synopsis

Save a machine, by name or ID, as the default destination for pb send: account-wide, or for
one terminal session with --session. The machine is looked up first, so a wrong name is refused.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb send destination set <machine> [flags]
```

### Examples

```
  pb send destination set laptop
  pb send destination set laptop --session S123
```

### Options

```
  -h, --help   help for set
      --json   print JSON
```

### Options inherited from parent commands

```
      --session string   terminal session ID for a session-specific destination
```

### SEE ALSO

* [pb send destination](pb_send_destination.md)	 - Show the default transfer destination

