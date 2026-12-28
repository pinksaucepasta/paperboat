## pb team delete

Delete a team

### Synopsis

Delete a team. Team-owned machines are revoked; personal resources stay with their owners.
Check pb team get first for machines and attached resources.

In a terminal pb asks you to type the team's name; a script passes --yes.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team delete <team> [flags]
```

### Examples

```
  pb team delete acme
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for delete
      --json              print canonical JSON
      --yes               do not ask for confirmation
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

