## pb session unshare

End sharing while preserving the owner's terminal

### Synopsis

End sharing for one session while preserving the owner's terminal and history. Teammates lose the shared grant, and guests who joined with a code are disconnected, also after the code stopped letting new people join.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session unshare <session-id> [flags]
```

### Examples

```
  pb session unshare session_abc123
```

### Options

```
  -h, --help   help for unshare
      --json   print canonical JSON
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

