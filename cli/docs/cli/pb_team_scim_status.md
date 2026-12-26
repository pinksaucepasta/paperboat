## pb team scim status

Show directory sync state, last sync and group roles

### Synopsis

Show the team's directory sync state: the connected directory and its state, the number of directory users, when it last synced and any problem, whether only mapped groups are provisioned, and every directory group with the team role it maps to. Owners, admins and auditors can read it. Use --json for every field.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team scim status <team> [flags]
```

### Examples

```
  pb team scim status acme
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb team scim](pb_team_scim.md)	 - Directory sync (SCIM) for a team (owners and admins)

