## pb team attach

Attach or detach an explicitly selected personal resource

### Synopsis

Attach one of your personal tunnels to the team so team grants can refer to it,
or detach it with --active=false. Only tunnels can be attached; a temporary one is a "preview".
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team attach <team> <preview|tunnel> <resource> [flags]
```

### Examples

```
  pb team attach acme preview blog
  pb team attach acme preview blog --active=false
```

### Options

```
      --active            attach resource; set false to detach (default true)
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for attach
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

