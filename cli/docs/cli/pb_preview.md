## pb preview

Expose a local target through a temporary preview

### Synopsis

Expose a local target through a temporary preview URL. The target is a bare port (3000
means http://127.0.0.1:3000), an http, https, h2c or tcp URL (http and https default to ports
80 and 443; a path opens the printed link there), or an absolute Unix socket path (also written
unix:///path).

A preview is public unless your workspace's policy sets another default (default_access). On the
Free plan browser visitors of a public preview sign in: you, and the people you add; APIs and
webhooks pass. --public, --private (only you) and --team (teammates you grant) choose for this
preview, --allow adds people by email, and pb preview access changes it later. --ttl limits its lifetime to at most 24h; 0
keeps it until stopped. --host-header sends a different Host to the origin, for servers that
allow-list one (a bare name without a port). --domain attaches a verified custom domain
and waits up to 15 minutes for its DNS and certificate.

The preview runs while the command runs; Ctrl+C stops it. --background hands it to this
computer's background service and returns once it is ready; it runs until pb preview stop (or --ttl) or until the computer
restarts. Use a tunnel (pb tunnel) for something permanent.

In a terminal, pb preview without a target opens the share screen: it lists the apps listening
on this computer, and Enter makes a link and copies it.

JSON output is supported with --json.

```
pb preview <port|url|path> [flags]
```

### Examples

```
  pb preview
  pb preview 3000
  pb preview https://127.0.0.1:8443 --private --ttl 2h
  pb preview 3000 --host-header myapp.test
  pb preview 3000 --background --json
```

### Options

```
      --allow strings        let these people open the private preview too, after signing in: email addresses or *@domain (comma-separated or repeatable; implies --private)
      --background           hand the preview to this computer's background service and return once ready (runs until stopped, --ttl, or the computer restarts; use a tunnel for something permanent)
      --domain stringArray   attach a verified custom domain (repeatable)
  -h, --help                 help for preview
      --host-header string   send this Host to the origin instead of the public host (http, https, h2c targets; for dev servers with a host allow-list)
      --json                 print the canonical preview resource as JSON
      --private              only you can open it
      --public               let anyone with the link open it (on Free, browser visitors sign in)
      --team                 teammates you grant access can open it
      --ttl duration         preview lifetime (maximum 24h); 0 keeps it until stopped (also with --background)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb preview access](pb_preview_access.md)	 - Show or change who can open this preview
* [pb preview delete](pb_preview_delete.md)	 - Delete a temporary preview
* [pb preview inspect](pb_preview_inspect.md)	 - Show daemon-local HTTP captures
* [pb preview ip-rules](pb_preview_ip-rules.md)	 - Show or set which client addresses may open this preview
* [pb preview list](pb_preview_list.md)	 - List temporary previews
* [pb preview replay](pb_preview_replay.md)	 - Deliberately replay one retained HTTP request to the same origin
* [pb preview status](pb_preview_status.md)	 - Show temporary preview status
* [pb preview stop](pb_preview_stop.md)	 - Stop a temporary preview

