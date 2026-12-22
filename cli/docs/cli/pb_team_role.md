## pb team role

Change a team member's role

### Synopsis

Change one member's role: admin, billing, auditor or member. Admins may only change
billing admins, auditors and members; appointing admins is an owner's job. The role changes who
manages the team, not the resource grants the member already has.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

