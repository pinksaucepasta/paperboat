## pb team sso enforce

Turn Require SSO on or off (shows who loses access first)

### Synopsis

Turn Require SSO on or off. When on, members reach the team only after an SSO sign-in within the SSO session length, set with --session. Turning it on first lists the members who would lose access until they sign in through SSO and asks; a script gets the exact command with --confirm to proceed. Open terminals and private access end soon after a member's sign-in runs out.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team sso enforce <team> <on|off> [flags]
```

### Examples

```
  pb team sso enforce acme on
```

### Options

```
      --confirm string   the review code printed when turning Require SSO on
  -h, --help             help for enforce
      --json             print JSON
      --session string   SSO session length, e.g. 24h or 7d (from 1 to 30 days)
```

### SEE ALSO

* [pb team sso](pb_team_sso.md)	 - Single sign-on for a team (owners and admins)

