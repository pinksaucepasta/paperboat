## pb team machine requests

List machines waiting for a team owner or admin

### Synopsis

List machines waiting for an owner or admin to accept them, one line each with machine ID,
name, state and who asked. Prints "No machines are waiting." when there are none.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine requests <team> [flags]
```

### Examples

```
  pb team machine requests acme
  pb team machine requests acme --json
```

### Options

```
  -h, --help   help for requests
      --json   print JSON
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

