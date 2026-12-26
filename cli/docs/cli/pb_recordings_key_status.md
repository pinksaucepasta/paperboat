## pb recordings key status

Show the team's recording key generation, whether you hold a copy and who is waiting for one

### Synopsis

Show the state of the team's recording key without changing it: the current generation (0 when the team has none yet; it is created when the first recording starts), whether you hold a copy of it, and which viewers with an ENV vault still wait for a copy. No key material is printed.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recordings key status [flags]
```

### Options

```
  -h, --help          help for status
      --json          print JSON
      --team string   team to show; defaults to the active workspace
```

### SEE ALSO

* [pb recordings key](pb_recordings_key.md)	 - Manage a team's recording key

