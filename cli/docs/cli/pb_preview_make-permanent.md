## pb preview make-permanent

Make a preview permanent: same link, no time limit

### Synopsis

Turn a running preview into a durable tunnel in place. The link stays the same, and so do who can
open it, the people you allowed, its IP rules, custom domains and team sharing; only the time limit
goes, and it keeps working after a restart. --name names the tunnel (1 to 63 letters, digits, ".",
"_" or "-"); without it the tunnel is named after the first part of the address. A shared file cannot be made permanent. Afterwards manage it with pb tunnel.

JSON output is supported with --json.

```
pb preview make-permanent <preview> [flags]
```

### Examples

```
  pb preview make-permanent preview_abc123
  pb preview make-permanent preview_abc123 --name web --json
```

### Options

```
  -h, --help          help for make-permanent
      --json          print the tunnel it became as JSON
      --name string   name of the tunnel it becomes (default: the first part of its address)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Expose a local target through a temporary preview

