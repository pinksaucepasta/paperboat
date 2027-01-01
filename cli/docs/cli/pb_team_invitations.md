## pb team invitations

Discover pending invitations received by you or administered for a team

### Synopsis

List pending invitations: the ones addressed to you, or with a team argument the ones
that team has outstanding (owners and admins). Each line shows invitation ID, team, recipient,
state and expiry. Filter with --q (email or ID); the list stops at --limit unless you pass --all.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team invitations [team] [flags]
```

### Examples

```
  pb team invitations
  pb team invitations acme --q ana
  pb team invitations --all --json
```

### Options

```
      --all         show every item, up to 10000
  -h, --help        help for invitations
      --json        print canonical JSON
      --limit int   show at most this many items (1-200) (default 50)
      --q string    filter by email or ID
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

