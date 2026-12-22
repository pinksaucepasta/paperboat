## pb machine list

List enrolled machines

### Synopsis

List your machines, phones included, online ones first, one per line: name,
state, when it was last seen and its system. Owner, tags and what you may do show when they differ between
machines; --wide always shows them, with the IDs. Filter with --tag (repeat it to require several tags),
--owner, --q and --state. The list stops at --limit unless you pass --all, and says how many
more exist.

With --json the output is {"version", "machines", "total"}.

JSON output is supported with --json.

```
pb machine list [flags]
```

### Examples

```
  pb machine list
  pb machine list --tag prod --tag ci
  pb machine list --state offline --json
```

### Options

```
      --all               show every item, up to 10000
  -h, --help              help for list
      --json              print JSON
      --limit int         show at most this many items (1-200) (default 50)
      --owner string      filter owner: mine, shared, or an authorized account ID
      --q string          filter by resource name or ID
      --state string      filter by resource state
      --tag stringArray   only machines with this tag (repeat for several)
      --wide              add IDs and what you may do on each machine
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb machine](pb_machine.md)	 - List, add, rename and remove machines

