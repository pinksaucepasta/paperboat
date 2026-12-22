## pb env team rotate

Replace the team's key; its variables stay

### Synopsis

Replace the team's key; its variables stay

Encrypts the team's variables again with a new key and gives it to every member who has access now. Nothing changes for them.

A team's variables are encrypted with a key that only the members you give it to hold.

JSON output is supported with --json.

```
pb env team rotate <team> [flags]
```

### Examples

```
  pb env team rotate team_abc123 --confirm "ROTATE ENV TEAM team_abc123"
```

### Options

```
      --confirm string   exact confirmation phrase: ROTATE ENV TEAM <team>
  -h, --help             help for rotate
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

