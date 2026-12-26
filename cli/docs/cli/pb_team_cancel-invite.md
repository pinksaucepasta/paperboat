## pb team cancel-invite

Cancel an outstanding invitation

### Synopsis

Cancel an invitation that has not been accepted yet, so it can no longer be used. Team
administrators can cancel invitations of their team; find the ID with pb team invitations <team>.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team cancel-invite <team> <invitation> [flags]
```

### Examples

```
  pb team invitations acme
  pb team cancel-invite acme inv_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for cancel-invite
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

