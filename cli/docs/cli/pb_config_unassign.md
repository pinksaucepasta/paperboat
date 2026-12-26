## pb config unassign

Remove a config repository assignment

### Synopsis

Remove a config repository assignment

Remove a repository assignment from the selected machine. The repository and its content remain; the confirmation names the local synchronization change.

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

