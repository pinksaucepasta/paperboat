## pb team machine share

Share your personal machine with a team; grants are separate. A team that approves new machines holds it until an owner or admin accepts it

### Synopsis

Share your personal machine with the team. You keep ownership; sharing alone lets nobody
use the machine, so add a grant with pb team machine grant. If the team requires approval for
new machines (approve_new_machines in its access policy), the machine waits until an owner or admin accepts it.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team machine share <team> <machine-id> [flags]
```

### Examples

```
  pb team machine share acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for share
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

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

