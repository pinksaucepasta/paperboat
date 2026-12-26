## pb session shared

List owned and explicitly shared terminal sessions

### Synopsis

List sessions you own and sessions explicitly shared with you. This inventory shows access, not a blanket right to all sessions on a team machine.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session shared [flags]
```

### Options

```
      --all            show every item, up to 10000
      --closed         filter explicitly by closed state
  -h, --help           help for shared
      --json           print canonical JSON
      --limit int      show at most this many items (1-200) (default 50)
      --owner string   filter owner: mine, shared, or an authorized account ID
      --q string       filter by resource name or ID
      --state string   filter by resource state
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

