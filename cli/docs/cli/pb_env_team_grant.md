## pb env team grant

Grant an account access to an encrypted ENV team scope

### Synopsis

Grant an account access to an encrypted ENV team scope

Give one account access to the selected encrypted team ENV scope. The addressed account accepts the grant automatically when its vault is unlocked and refreshed.

Team ENV scopes have their own encrypted keys and explicit account grants. Rotation preserves values while replacing access keys; reset discards values. Review the confirmation and affected members before changing custody.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env team](pb_env_team.md)	 - Manage encrypted ENV team scopes

