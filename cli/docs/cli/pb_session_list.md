## pb session list

List terminal sessions on every machine, or on one

### Synopsis

List terminal sessions on every machine, or on one

Without a machine, list the sessions on every machine of the workspace (the same list on every computer); with one, only that machine's. Shows the automatic application title or foreground process and current directory where observed. “Started in” labels the launch directory when current metadata is unavailable. --wide adds the session ID; choose an exact session ID for attach, rename, close, or sharing.

Terminal sessions persist independently of a single connection and can be reattached after a disconnect. Sharing grants explicit access to a named session. Closing, deleting, and removing a participant have different effects; inspect the selected session before acting.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

