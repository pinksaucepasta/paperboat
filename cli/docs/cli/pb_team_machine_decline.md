## pb team machine decline

Decline a machine a member asked to add to the team

### Synopsis

Decline a machine a member asked to add to the team. Only owners and admins can.
--generation is optional: without it the command uses the team's current generation.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine decline <team> <machine-id> [flags]
```

### Examples

```
  pb team machine decline acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for decline
      --json              print canonical JSON
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

