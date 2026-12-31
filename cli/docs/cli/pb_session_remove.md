## pb session remove

Remove a teammate, including access through an all-team grant

### Synopsis

Remove one teammate from a session, including access that came through an all-team grant, or one guest who joined with a code (by the ID `pb session participants` shows). The join code then lets nobody new in, and people who are already in stay. The owner's session remains active for other authorized participants.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session remove <session-id> <account-id> [flags]
```

### Examples

```
  pb session remove session_abc123 account_abc123
```

### Options

```
  -h, --help   help for remove
      --json   print canonical JSON
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

