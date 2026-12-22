## pb env team revoke

Rotate an ENV team scope and revoke selected members

### Synopsis

Rotate an ENV team scope and revoke selected members

Remove selected members and also rotate the team scope key. Removing a member never requires this: removal already revokes access and deletes their key copy; rotate only to lock out a copy they may have saved. --total-loss chooses the destructive recovery path when preserving existing values is impossible.

Team ENV scopes have their own encrypted keys and explicit account grants. Rotation preserves values while replacing access keys; reset discards values. Review the confirmation and affected members before changing custody.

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

* [pb env team](pb_env_team.md)	 - Manage encrypted ENV team scopes

