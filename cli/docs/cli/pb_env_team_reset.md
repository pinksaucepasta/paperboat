## pb env team reset

Delete every team variable and start again with a new key

### Synopsis

For when nobody has the key any more. Every variable set for the team is deleted for good; variables members set for themselves stay.

A team's variables are encrypted with a key that only the members you give it to hold.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env team reset <team> [flags]
```

### Examples

```
  pb env team reset team_abc123
```

### Options

```
  -h, --help   help for reset
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over

