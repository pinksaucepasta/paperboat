## pb team attach

Attach or detach an explicitly selected personal resource

### Synopsis

Attach one of your personal tunnels to the team so team grants can refer to it,
or detach it with --active=false. Only tunnels can be attached.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team attach <team> tunnel <resource> [flags]
```

### Examples

```
  pb team attach acme tunnel blog
  pb team attach acme tunnel blog --active=false
```

### Options

```
      --active            attach resource; set false to detach (default true)
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for attach
      --json              print canonical JSON
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

