## pb team delete

Delete a team

### Synopsis

Delete a team. Team-owned machines are revoked; personal resources stay with their owners.
Check pb team get first for machines and attached resources.

--confirm must repeat the exact team ID, so a typo cannot delete the wrong team.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team delete <team> [flags]
```

### Examples

```
  pb team delete acme --confirm acme
```

### Options

```
      --confirm string    exact team identifier
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for delete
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

