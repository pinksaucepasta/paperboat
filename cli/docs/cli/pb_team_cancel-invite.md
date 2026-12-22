## pb team cancel-invite

Cancel an outstanding invitation

### Synopsis

Cancel an invitation that has not been accepted yet, so it can no longer be used. Team
administrators can cancel invitations of their team; find the ID with pb team invitations <team>.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

