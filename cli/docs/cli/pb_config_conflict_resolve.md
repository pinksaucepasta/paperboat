## pb config conflict resolve

Choose the machine or repository version

### Synopsis

Resolve one exact path with --keep to select the machine or repository version. Edit the file on the machine first if needed; the chosen direction is recorded for the next synchronization step.

Conflicts identify exact paths whose local and repository versions cannot be merged automatically. Review the affected path before choosing a side; resolution records a deliberate decision for the next synchronization step.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config conflict resolve <machine> <path> [flags]
```

### Examples

```
  pb config conflict resolve homelab .zshrc --keep machine
  pb config conflict resolve homelab .zshrc --keep repository
```

### Options

```
  -h, --help          help for resolve
      --json          print JSON
      --keep string   version to keep: machine or repository
```

### SEE ALSO

* [pb config conflict](pb_config_conflict.md)	 - Inspect and resolve configuration conflicts

