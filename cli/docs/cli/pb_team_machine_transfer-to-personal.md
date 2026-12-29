## pb team machine transfer-to-personal

Return a team-owned machine to the personal account that enrolled it

### Synopsis

Return a team-owned machine to the personal account that enrolled it. pb asks first;
a script passes --yes.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine transfer-to-personal <team> <machine-id> [flags]
```

### Examples

```
  pb team machine transfer-to-personal acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for transfer-to-personal
      --json              print canonical JSON
      --yes               do not ask for confirmation
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

