## pb preview key

Manage access keys, for scripts and webhooks that can't sign in

### Synopsis

An access key lets a script, app or webhook sender use this preview without signing in, when it is
not open to anyone. A key works for API calls, WebSockets and downloads, never for opening a page in
a browser. It lasts until you delete it, and a preview has at most 10.

Send it in the header Paperboat-Access-Token. A sender that cannot set headers takes the link with
?paperboat-access-token= and the key. Paperboat removes both before your app sees the request.

With --json, this command group lists its available commands.

```
pb preview key [flags]
```

### Examples

```
  pb preview key create preview_abc123 "deploy hook"
  pb preview key list preview_abc123
  pb preview key delete preview_abc123 "deploy hook"
```

### Options

```
  -h, --help   help for key
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Share a local app with a tunnel that ends by itself
* [pb preview key create](pb_preview_key_create.md)	 - Create an access key and show it once
* [pb preview key delete](pb_preview_key_delete.md)	 - Delete an access key, by name or ID
* [pb preview key list](pb_preview_key_list.md)	 - List access keys

