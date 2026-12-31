## pb team scim token

Create a token for your identity provider

### Synopsis

Create a token for your identity provider and print it with the address to enter there. It is shown only once. The first token turns SCIM on. A team can have two, so that you can enter the new one before you remove the old one on the team's Security page.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team scim token <team> [flags]
```

### Examples

```
  pb team scim token acme
```

### Options

```
  -h, --help   help for token
      --json   print JSON
```

### SEE ALSO

* [pb team scim](pb_team_scim.md)	 - People and groups from your company (SCIM) for a team (owners and admins)

