## pb machine rename

Rename a machine

### Synopsis

Rename a machine, selected by its current name or ID. Any name works: like Tailscale it is
lowercased, accents are dropped and other characters become hyphens ("Zoë's Mac" becomes
zoes-mac); the assigned name is printed. An app machine keeps its name as typed. Its ID and grants
stay as they are. Afterwards the local machine list refreshes, so the new name resolves at once.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb machine rename <machine> <name> [flags]
```

### Examples

```
  pb machine rename old-name db-1
  pb machine rename m_abc123 db-1 --json
```

### Options

```
  -h, --help   help for rename
      --json   print JSON
```

### SEE ALSO

* [pb machine](pb_machine.md)	 - List, add, rename and remove machines

