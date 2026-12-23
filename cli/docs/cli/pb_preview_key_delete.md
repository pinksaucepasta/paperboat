## pb preview key delete

Delete an access key, by name or ID

### Synopsis

Deletes an access key of this preview, by its name or ID, after asking. Requests and WebSockets that
use the key end within seconds, and scripts and webhooks that still send it are refused.

JSON output is supported with --json.

```
pb preview key delete <preview> <key> [flags]
```

### Examples

```
  pb preview key delete preview_abc123 "deploy hook"
```

### Options

```
  -h, --help   help for delete
      --json   print JSON
  -y, --yes    delete without asking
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

