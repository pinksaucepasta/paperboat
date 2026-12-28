## pb env team revoke

Replace the team's key and leave some members out

### Synopsis

Removing someone from the team already ends their access; use this to also lock out a copy of the key they may have kept. --total-loss deletes the variables instead of keeping them.

A team's variables are encrypted with a key that only the members you give it to hold.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env team revoke <team> [flags]
```

### Examples

```
  pb env team revoke team_abc123 --remove account_abc123
```

### Options

```
  -h, --help                 help for revoke
      --json                 print JSON
      --remove stringArray   account to remove; repeat for multiple accounts
      --total-loss           discard the previous team values while rotating the team key
      --yes                  do not ask for confirmation
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over

