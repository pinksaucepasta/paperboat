## pb team get

Show one team: members, machines and permissions

### Synopsis

Show one team: its owner, current generation, state (active, suspended or deleted), the
members and resource grants, the machines shared with or owned by the team, and the team's ENV
status.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team get <team> [flags]
```

### Examples

```
  pb team get acme
  pb team get acme --json
```

### Options

```
  -h, --help   help for get
      --json   print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

