## pb session list

List terminal sessions on every machine, or on one

### Synopsis

Without a machine, list the sessions on every machine of the workspace (the same list on every computer); with one, only that machine's. Shows the automatic application title or foreground process and current directory where observed. “Started in” labels the launch directory when current metadata is unavailable. --wide adds the session ID; choose an exact session ID for attach, rename, close, or sharing.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session list [machine] [flags]
```

### Options

```
      --all            show every item, up to 10000
      --closed         filter explicitly by closed state
  -h, --help           help for list
      --json           print JSON
      --limit int      show at most this many items (1-200) (default 50)
      --owner string   filter owner: mine, shared, or an authorized account ID
      --q string       filter by resource name or ID
      --state string   filter by resource state
      --wide           include immutable IDs
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

