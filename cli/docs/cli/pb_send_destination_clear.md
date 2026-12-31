## pb send destination clear

Clear the default transfer destination

### Synopsis

Clear the saved default send destination, account-wide or for one --session. Transfers
already made and files already received are unaffected; later sends need --to again.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb send destination clear [flags]
```

### Examples

```
  pb send destination clear
```

### Options

```
  -h, --help   help for clear
      --json   print JSON
```

### Options inherited from parent commands

```
      --session string   terminal session ID for a session-specific destination
```

### SEE ALSO

* [pb send destination](pb_send_destination.md)	 - Show the default transfer destination

