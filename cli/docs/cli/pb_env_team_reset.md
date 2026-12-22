## pb env team reset

Delete every team variable and start again with a new key

### Synopsis

Delete every team variable and start again with a new key

For when nobody has the key any more. Every variable set for the team is deleted for good; variables members set for themselves stay.

A team's variables are encrypted with a key that only the members you give it to hold.

JSON output is supported with --json.

```
pb env team reset <team> [flags]
```

### Examples

```
  pb env team reset team_abc123 --confirm "RESET ENV TEAM team_abc123"
```

### Options

```
      --confirm string   exact confirmation phrase: RESET ENV TEAM <team>
  -h, --help             help for reset
      --json             print JSON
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

