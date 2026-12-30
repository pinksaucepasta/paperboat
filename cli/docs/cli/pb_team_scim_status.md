## pb team scim status

Show people, groups and roles from your company

### Synopsis

Show whether SCIM is on, the address for your provider, the number of people it sent, when they were last applied and any problem, whether only people in mapped groups join, and every group with the team role it gives. Owners, admins and auditors can read it. Use --json for every field.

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

* [pb team scim](pb_team_scim.md)	 - People and groups from your company (SCIM) for a team (owners and admins)

