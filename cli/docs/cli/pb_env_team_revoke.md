## pb env team revoke

Replace the team's key and leave some members out

### Synopsis

Replace the team's key and leave some members out

Removing someone from the team already ends their access; use this to also lock out a copy of the key they may have kept. --total-loss deletes the variables instead of keeping them.

A team's variables are encrypted with a key that only the members you give it to hold.

JSON output is supported with --json.

```
pb env team revoke <team> [flags]
```

### Examples

```
  pb env team revoke team_abc123 --remove account_abc123 --confirm "ROTATE ENV TEAM team_abc123"
```

### Options

```
      --confirm string       exact confirmation phrase for this destructive rotation
  -h, --help                 help for revoke
      --json                 print JSON
      --remove stringArray   account to remove; repeat for multiple accounts
      --total-loss           discard the previous team values while rotating the team key
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over

