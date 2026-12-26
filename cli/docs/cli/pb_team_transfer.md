## pb team transfer

Transfer team ownership

### Synopsis

Transfer team ownership to another member's account. Only an owner can transfer ownership.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team transfer <team> <account> [flags]
```

### Examples

```
  pb team transfer acme ana@example.test
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for transfer
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

