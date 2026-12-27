## pb env team grant

Give a member the team's key, so they can use its variables

### Synopsis

The member also needs permission to read the team's variables (Environment, Settings in the console). They get the key the next time they unlock.

A team's variables are encrypted with a key that only the members you give it to hold.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env team grant <team> <account> [flags]
```

### Examples

```
  pb env team grant team_abc123 account_abc123
```

### Options

```
  -h, --help   help for grant
      --json   print JSON
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over

