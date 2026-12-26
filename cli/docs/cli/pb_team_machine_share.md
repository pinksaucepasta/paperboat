## pb team machine share

Share your personal machine with a team (grants are separate)

### Synopsis

Share your personal machine with the team. You keep ownership; sharing alone lets nobody
use the machine, so add a grant with pb team machine grant. If the team requires approval for
new machines (approve_new_machines in its access policy), the machine waits until an owner or admin accepts it.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

