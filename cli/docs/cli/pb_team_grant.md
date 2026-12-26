## pb team grant

Set or revoke an explicit resource permission

### Synopsis

Give one member a permission on one resource, or revoke it with --active=false. The
permission is read or write for an ENV vault (env), and use, manage, inspect or replay for a
tunnel. Each permission stands alone: manage does not imply inspect, and inspect does
not imply replay. Team membership alone grants none of them.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team grant <team> <account> <env|tunnel> <resource> <permission> [flags]
```

### Examples

```
  pb team grant acme ana@example.test env vault1 read
  pb team grant acme ana@example.test tunnel blog manage
  pb team grant acme ana@example.test tunnel blog manage --active=false
```

### Options

```
      --active            grant permission; set false to revoke (default true)
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for grant
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

