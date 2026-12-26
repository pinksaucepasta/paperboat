## pb config conflict list

List current path conflicts

### Synopsis

List current path conflicts

List unresolved paths for one machine or across assigned machines. Each entry identifies the path that needs review before synchronization can continue.

Conflicts identify exact paths whose local and repository versions cannot be merged automatically. Review the affected path before choosing a side; resolution records a deliberate decision for the next synchronization step.

```
pb config conflict list [machine] [flags]
```

### Options

```
  -h, --help   help for list
      --json   print JSON
```

### SEE ALSO

* [pb config conflict](pb_config_conflict.md)	 - Inspect and resolve configuration conflicts

