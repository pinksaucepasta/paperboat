## pb reset

Remove the current Paperboat setup before fresh enrollment

### Synopsis

Remove the current Paperboat setup before fresh enrollment

Remove the current local Paperboat setup. It asks once in a terminal; --yes skips the question (required without a terminal). With --enrollment-token-file the computer is added again afterwards. Use uninstall for a complete local removal.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

