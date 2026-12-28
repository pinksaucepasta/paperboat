## pb config unassign

Remove a config repository assignment

### Synopsis

Remove a repository assignment from the selected machine. The repository and its content remain; the confirmation names the local synchronization change. Check pb config status afterwards to confirm the assignment is gone.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config unassign <machine> [flags]
```

### Examples

```
  pb config unassign homelab
```

### Options

```
  -h, --help   help for unassign
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

