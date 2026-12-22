## pb team leave

Leave a team

### Synopsis

Leave a team yourself. An owner must transfer ownership first (pb team transfer) before
leaving.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team leave <team> [flags]
```

### Examples

```
  pb team leave acme
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for leave
      --json              print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

