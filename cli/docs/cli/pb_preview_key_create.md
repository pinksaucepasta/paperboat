## pb preview key create

Create an access key and show it once

### Synopsis

Creates an access key for this preview and prints it once, with a ready curl line and a webhook link that
carries the key. Copy it now: only a hash is stored. The key works until you delete it.

JSON output is supported with --json.

```
pb preview key create <preview> <name> [flags]
```

### Examples

```
  pb preview key create preview_abc123 "deploy hook"
```

### Options

```
  -h, --help   help for create
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview key](pb_preview_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

