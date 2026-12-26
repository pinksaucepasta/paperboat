## pb tunnel list

List tunnels

### Synopsis

List tunnels you can see, temporary ones too: name, link, access and state (--json has the IDs). Filter with --q
(name or ID), --state and --owner (mine, shared or an authorized account ID); page with
--cursor and --limit (1-200, default 100). --state is live, paused or ended; ended ones are left out without it.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel list [flags]
```

### Examples

```
  pb tunnel list
  pb tunnel list --state paused --limit 50
  pb tunnel list --owner mine --json
```

### Options

```
      --cursor string   continue a previous page
  -h, --help            help for list
      --json            print canonical JSON
      --limit int       maximum results (1-200) (default 100)
      --owner string    filter owner: mine, shared, or an authorized account ID
      --q string        filter by resource name or ID
      --state string    filter by resource state
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

