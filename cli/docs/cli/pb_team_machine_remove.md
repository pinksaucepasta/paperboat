## pb team machine remove

Revoke a team-owned machine's enrollment

### Synopsis

Revoke a team-owned machine's enrollment without handing it to a person. This cannot be
undone: in a terminal pb asks you to type the machine's name; a script passes --yes. If the machine
was lost or compromised, rotate the team's ENV keys afterwards.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine remove <team> <machine-id> [flags]
```

### Examples

```
  pb team machine remove acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for remove
      --json              print canonical JSON
      --yes               do not ask for confirmation
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

