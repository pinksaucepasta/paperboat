## pb tunnel key delete

Delete an access key, by name or ID

### Synopsis

Deletes an access key of this tunnel, by its name or ID, after asking. Requests and WebSockets that
use the key end within seconds, and scripts and webhooks that still send it are refused.

JSON output is supported with --json.

```
pb tunnel key delete <tunnel> <key> [flags]
```

### Examples

```
  pb tunnel key delete web "deploy hook"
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

* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

