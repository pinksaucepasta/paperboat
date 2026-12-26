## pb env team rotate

Replace the team's key; its variables stay

### Synopsis

Encrypts the team's variables again with a new key and gives it to every member who has access now. Nothing changes for them.

A team's variables are encrypted with a key that only the members you give it to hold.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env team rotate <team> [flags]
```

### Examples

```
  pb env team rotate team_abc123 --yes
```

### Options

```
  -h, --help   help for rotate
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over

