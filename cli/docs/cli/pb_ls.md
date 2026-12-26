## pb ls

List your machines (short for pb machine list)

### Synopsis

The same as pb machine list. List your machines, phones included, online ones first, one per line: name,
state, when it was last seen and its system. Owner, tags and what you may do show when they differ between
machines; --wide always shows them, with the IDs. Filter with --tag (repeat it to require several tags),
--owner, --q and --state. The list stops at --limit unless you pass --all, and says how many
more exist.

With --json the output is {"version", "machines", "total"}.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb ls [flags]
```

### Examples

```
  pb ls
  pb ls --tag prod --tag ci
  pb ls --state offline --json
```

### Options

```
      --all               show every item, up to 10000
  -h, --help              help for ls
      --json              print JSON
      --limit int         show at most this many items (1-200) (default 50)
      --owner string      filter owner: mine, shared, or an authorized account ID
      --q string          filter by resource name or ID
      --state string      filter by resource state
      --tag stringArray   only machines with this tag (repeat for several)
      --wide              add IDs and what you may do on each machine
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

