## pb reset

Remove the current Paperboat setup before fresh enrollment

### Synopsis

Remove the current local Paperboat setup. It asks once in a terminal; --yes skips the question (required without a terminal). With --enrollment-token-file the computer is added again afterwards. Use uninstall for a complete local removal.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb reset [flags]
```

### Examples

```
  pb reset
  pb reset --yes --enrollment-token-file "$HOME/pb-token"
```

### Options

```
      --enrollment-token-file string   optional absolute owner-only enrollment token file; the computer is added again with it after the reset
  -h, --help                           help for reset
      --json                           print JSON
      --state-root string              runtime state directory that holds an unfinished enrollment to resume
  -y, --yes                            reset without asking
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

