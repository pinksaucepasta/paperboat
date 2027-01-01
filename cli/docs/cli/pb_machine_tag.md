## pb machine tag

Show or change a machine's tags

### Synopsis

Show a machine's tags, or change them in the active workspace's policy: add
or remove tags, or set the full list. Tags are tag:<name> (the tag: prefix may be
left out). A tag that does not exist yet is created; a tag left with no machines
is removed unless a rule uses it. A change that gives or takes anyone's access
(rules on the tag) is printed and must be confirmed; --yes confirms it. Members
may tag only machines they shared.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb machine tag <machine> [add|remove|set] [tag...] [flags]
```

### Examples

```
  pb machine tag db
  pb machine tag db add prod ci
  pb machine tag db remove ci --yes
  pb machine tag db set prod
```

### Options

```
  -h, --help   help for tag
      --json   print JSON
      --yes    confirm the printed access changes without asking
```

### SEE ALSO

* [pb machine](pb_machine.md)	 - List, add, rename and remove machines

