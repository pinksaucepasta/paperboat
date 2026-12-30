## pb session join

Join an explicitly shared terminal with recent output

### Synopsis

Join an explicitly shared terminal by session ID. Your viewer or interactive role comes from the owner's grant; joining does not create a new ownership session.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session join <session-id> [flags]
```

### Examples

```
  pb session join session_abc123
```

### Options

```
  -h, --help   help for join
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

