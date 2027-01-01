## pb team leave

Leave a team

### Synopsis

Leave a team yourself. An owner must transfer ownership first (pb team transfer) before
leaving.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

