## pb env team

Share a team's variables: give members the key, replace it, start over

### Synopsis

The owner turns team variables on once with create, then gives each member the key with grant. Set them with pb env set <name> --team.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env team [flags]
```

### Options

```
  -h, --help   help for team
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env team create](pb_env_team_create.md)	 - Turn on shared variables for a team (its owner, once)
* [pb env team grant](pb_env_team_grant.md)	 - Give a member the team's key, so they can use its variables
* [pb env team reset](pb_env_team_reset.md)	 - Delete every team variable and start again with a new key
* [pb env team revoke](pb_env_team_revoke.md)	 - Replace the team's key and leave some members out
* [pb env team rotate](pb_env_team_rotate.md)	 - Replace the team's key; its variables stay

