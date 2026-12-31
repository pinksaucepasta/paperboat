## pb inbox requests

List team file requests

### Synopsis

List team file requests, one per line: request ID, sender account, number of files,
status and expiry. A request is a sender asking to deliver an exact set of files; approve or
decline it by its request ID. Filter with --owner, --q and --state; the list stops at --limit
unless you pass --all.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb inbox requests [flags]
```

### Examples

```
  pb inbox requests
  pb inbox requests --state pending --json
```

### Options

```
      --all            show every item, up to 10000
  -h, --help           help for requests
      --json           print JSON
      --limit int      show at most this many items (1-200) (default 50)
      --owner string   filter owner: mine, shared, or an authorized account ID
      --q string       filter by resource name or ID
      --state string   filter by resource state
```

### SEE ALSO

* [pb inbox](pb_inbox.md)	 - See files sent to you and answer requests

