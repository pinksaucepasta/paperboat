## pb team grant

Set or revoke an explicit resource permission

### Synopsis

Give one member a permission on one resource, or revoke it with --active=false. The
permission is read or write for an ENV vault (env), and use, manage, inspect or replay for a
preview (a temporary tunnel) or tunnel. Each permission stands alone: manage does not imply inspect, and inspect does
not imply replay. Team membership alone grants none of them.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team grant <team> <account> <env|preview|tunnel> <resource> <permission> [flags]
```

### Examples

```
  pb team grant acme ana@example.test env vault1 read
  pb team grant acme ana@example.test preview blog manage
  pb team grant acme ana@example.test preview blog manage --active=false
```

### Options

```
      --active            grant permission; set false to revoke (default true)
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for grant
      --json              print canonical JSON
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

