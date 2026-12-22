## pb env team create

Turn on shared variables for a team (its owner, once)

### Synopsis

Turn on shared variables for a team (its owner, once)

Only the team's owner can do this. Afterwards set variables with pb env set <name> --team, and give each member the key with pb env team grant.

A team's variables are encrypted with a key that only the members you give it to hold.

JSON output is supported with --json.

```
pb env team create <team> [flags]
```

### Examples

```
  pb env team create team_abc123
```

### Options

```
  -h, --help   help for create
      --json   print JSON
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

