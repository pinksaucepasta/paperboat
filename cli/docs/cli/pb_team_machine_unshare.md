## pb team machine unshare

Withdraw the team's grants while retaining personal ownership

### Synopsis

Withdraw the team's access to a machine of yours. Its grants end, the services published on
it in that team are removed, and you stay the owner.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine unshare <team> <machine-id> [flags]
```

### Examples

```
  pb team machine unshare acme m_abc123
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for unshare
      --json              print canonical JSON
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

