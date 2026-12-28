## pb team sso status

Show SSO connection, verified domains, Require SSO and exemptions

### Synopsis

Show the team's single sign-on state as last read from WorkOS: the identity provider connection and its state, verified and pending domains, whether Require SSO is on and its SSO session length, JIT provisioning, and the members marked SSO exempt. Owners, admins and auditors can read it. Use --json for every field.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team sso status <team> [flags]
```

### Examples

```
  pb team sso status acme
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb team sso](pb_team_sso.md)	 - Single sign-on for a team (owners and admins)

