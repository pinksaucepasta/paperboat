## pb preview list

List tunnels that end by themselves

### Synopsis

List the tunnels that end by themselves: link, access, app, state, when it ends and ID. Only active ones
are shown by default; --all adds those that ended in the last 30 days, and --state picks one state. Filter with
--q and --owner; page with --cursor and --limit (1-200, default 100). Use an ID with
status, inspect, replay, stop or delete.

JSON output is supported with --json.

```
pb preview list [flags]
```

### Examples

```
  pb preview list
  pb preview list --all
  pb preview list --state active --json
```

### Options

```
      --all             include ended ones (kept 30 days after they end)
      --cursor string   continue a previous page
  -h, --help            help for list
      --json            print the tunnels as JSON
      --limit int       maximum results (1-200) (default 100)
      --owner string    filter owner: mine, shared, or an authorized account ID
      --q string        filter by resource name or ID
      --state string    filter by resource state
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Share a local app with a tunnel that ends by itself

