## pb tunnel key

Manage access keys, for scripts and webhooks that can't sign in

### Synopsis

An access key lets a script, app or webhook sender use this tunnel without signing in, when it is
not open to anyone. A key works for API calls, WebSockets and downloads, never for opening a page in
a browser. It lasts until you delete it, and a tunnel has at most 10.

Send it in the header Paperboat-Access-Token. A sender that cannot set headers takes the link with
?paperboat-access-token= and the key. Paperboat removes both before your app sees the request.

With --json, this command group lists its available commands.

```
pb tunnel key [flags]
```

### Examples

```
  pb tunnel key create web "deploy hook"
  pb tunnel key list web
  pb tunnel key delete web "deploy hook"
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

* [pb tunnel](pb_tunnel.md)	 - Share a port on an address that stays the same
* [pb tunnel key create](pb_tunnel_key_create.md)	 - Create an access key and show it once
* [pb tunnel key delete](pb_tunnel_key_delete.md)	 - Delete an access key, by name or ID
* [pb tunnel key list](pb_tunnel_key_list.md)	 - List access keys

