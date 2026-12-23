## pb preview

Share a local app with a tunnel that ends by itself

### Synopsis

Share a local app with a tunnel that ends by itself: it runs in this terminal until Ctrl+C. The target is a bare port (3000
means http://127.0.0.1:3000), an http, https, h2c or tcp URL (http and https default to ports
80 and 443; a path opens the printed link there), or an absolute Unix socket path (also written
unix:///path).

It is public unless your workspace's policy sets another default (default_access). On the
Free plan a public tunnel is open only to you and the people you add, who sign in. --public,
--private (only you) and --team (teammates you grant) choose for this
one, --allow adds people by email, and pb preview access changes it later. --ttl sets how long the
link stays up, at most 24h; without it the tunnel stays until you stop it. --domain serves it at a
verified custom domain too, and waits up to 15 minutes for its certificate. --host-header sends a
different Host to the app, for servers that allow-list one (a bare name without a port).

To keep it without the terminal, --background hands it to this computer's background service and returns once it is ready; it runs until pb preview stop (or --ttl) or until the computer
restarts. pb preview make-permanent keeps the same link for good, and pb tunnel
create makes one that stays from the start.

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
      --public               let anyone with the link open it (on Free, only you and the people you add)
      --private              only you can open it
      --team                 teammates you grant access can open it
      --allow strings        let these people open it too, after signing in: email addresses or *@domain (comma-separated or repeatable; implies --private)
      --ttl duration         how long the link stays up, such as 30m or 24h; without it, until you stop or delete it
      --domain strings       serve it at this verified custom domain too (repeatable)
      --host-header string   send this Host to the app instead of the public host (http, https, h2c targets; for dev servers with a host allow-list)
      --background           hand it to this computer's background service and return once ready (runs until stopped, --ttl, or the computer restarts; pb tunnel create makes one that stays)
      --json                 print the tunnel as JSON
  -h, --help                 help for preview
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
* [pb preview delete](pb_preview_delete.md)	 - Delete a temporary tunnel
* [pb preview inspect](pb_preview_inspect.md)	 - Show daemon-local HTTP captures
* [pb preview ip-rules](pb_preview_ip-rules.md)	 - Show or set which client addresses may open this preview
* [pb preview key](pb_preview_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in
* [pb preview list](pb_preview_list.md)	 - List tunnels that end by themselves
* [pb preview make-permanent](pb_preview_make-permanent.md)	 - Keep a temporary tunnel: same link, no time limit
* [pb preview replay](pb_preview_replay.md)	 - Send one captured HTTP request again, as it was or edited
* [pb preview status](pb_preview_status.md)	 - Show a temporary tunnel's status
* [pb preview stop](pb_preview_stop.md)	 - Stop a temporary tunnel

