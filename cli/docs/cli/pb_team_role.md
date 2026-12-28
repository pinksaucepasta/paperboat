## pb team role

Change a team member's role

### Synopsis

Change one member's role: admin, billing, auditor or member. Admins may only change
billing admins, auditors and members; appointing admins is an owner's job. The role changes who
manages the team, not the resource grants the member already has.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team role <team> <account> <admin|billing|auditor|member> [flags]
```

### Examples

```
  pb team role acme ana@example.test auditor
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for role
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

