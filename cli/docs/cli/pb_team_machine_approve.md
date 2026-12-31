## pb team machine approve

Accept a machine a member asked to add to the team

### Synopsis

Accept a machine a member asked to add to the team (see pb team machine requests). Only
owners and admins can. --generation is optional here: without it the command uses the team's
current generation.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine approve <team> <machine-id> [flags]
```

### Examples

```
  pb team machine requests acme
  pb team machine approve acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for approve
      --json              print canonical JSON
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

