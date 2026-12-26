## pb config conflict show

Show a current path conflict

### Synopsis

Display the path, reason and current status for one conflict on a machine. Edit the file on the machine if needed, then choose which version to keep with resolve.

Conflicts identify exact paths whose local and repository versions cannot be merged automatically. Review the affected path before choosing a side; resolution records a deliberate decision for the next synchronization step.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config conflict show <machine> <path> [flags]
```

### Examples

```
  pb config conflict show homelab .zshrc
```

### Options

```
  -h, --help   help for show
      --json   print JSON
```

### SEE ALSO

* [pb config conflict](pb_config_conflict.md)	 - Inspect and resolve configuration conflicts

