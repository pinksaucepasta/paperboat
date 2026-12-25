## pb tunnel list

List tunnels

### Synopsis

List tunnels you can see, temporary ones too: name, link, access and state (--json has the IDs). Filter with --q
(name or ID), --state and --owner (mine, shared or an authorized account ID); page with
--cursor and --limit (1-200, default 100). --state is live, paused or ended; ended ones are left out without it.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

