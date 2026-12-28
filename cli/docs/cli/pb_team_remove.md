## pb team remove

Remove a team member

### Synopsis

Remove a member from the team. Their team access and adopted defaults end at once.
Independently granted Git access and files or secrets they already received remain with them.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team remove <team> <account> [flags]
```

### Examples

```
  pb team remove acme ana@example.test
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for remove
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

