## pb session rename

Rename a terminal session

### Synopsis

Change the display name of one durable session. This is an identity label, not a bulk rename; the default session cannot be renamed. Use pb session list --wide to find the session ID of an exact session.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session rename <machine> <session> <new-name> [flags]
```

### Examples

```
  pb session rename Studio sess-1234 demo
```

### Options

```
  -h, --help   help for rename
      --json   print JSON
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

