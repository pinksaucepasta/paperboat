## pb team list

List teams

### Synopsis

List the teams this account belongs to: your role, and how many members and machines each
has. Use pb team get for the members, permissions and machines themselves.

JSON output is supported with --json.

```
pb team list [flags]
```

### Examples

```
  pb team list
  pb team list --json
```

### Options

```
  -h, --help   help for list
      --json   print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

