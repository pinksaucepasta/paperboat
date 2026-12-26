## pb team sso exempt

Mark or unmark a member as SSO exempt (break-glass)

### Synopsis

Mark a member as SSO exempt so they keep access to the team without SSO, for contractors and emergency admins, or remove the mark with --remove. The owner is always exempt. Only a few members may be exempt, and every access without SSO is recorded in the audit log once a day per person.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team sso exempt <team> <account> [flags]
```

### Examples

```
  pb team sso exempt acme account_abc123
```

### Options

```
  -h, --help     help for exempt
      --json     print JSON
      --remove   remove the exemption
```

### SEE ALSO

* [pb team sso](pb_team_sso.md)	 - Single sign-on for a team (owners and admins)

