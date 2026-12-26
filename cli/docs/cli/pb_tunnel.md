## pb tunnel

Share a local app, and manage every link you made

### Synopsis

Share a local app: pb tunnel 3000 gives port 3000 a public address that works at once and ends with this command (Ctrl+C).
pb 3000 is short for it. The target is a port (3000 means http://127.0.0.1:3000), an http, https, h2c or tcp URL (http and https
default to ports 80 and 443; a path opens the printed link there), or an absolute Unix socket path (also written unix:///path).
In a terminal, pb tunnel alone opens the share screen: the apps on this computer and every link you made.

It is public unless your workspace's policy sets another default (default_access). On the
Free plan a public tunnel is open only to you and the people you add, who sign in. --public,
--private (only you) and --team (teammates you grant) choose for this
one, --allow adds people by email, and pb tunnel access changes it later. --ttl sets how long the
link stays up, at most 24h. --domain serves it at a
verified custom domain too, and waits up to 15 minutes for its certificate. --host-header sends a
different Host to the app, for servers that allow-list one (a bare name without a port). Plan limits apply only on a server with plans.

To keep it without the terminal, --background hands it to this computer's background service and returns once it is ready; it
runs until pb tunnel delete (or --ttl) or until the computer restarts. For an address that stays, use pb tunnel create, or
pb tunnel make-permanent to keep the link you already have.

The commands below work on every tunnel, whichever way it was made.

JSON output is supported with --json.

```
pb tunnel [port|url|path] [flags]
```

### Examples

```
  pb tunnel 3000
  pb tunnel https://127.0.0.1:8443 --private --ttl 2h
  pb tunnel 3000 --host-header myapp.test
  pb tunnel 3000 --background --json
  pb tunnel create web 8080
  pb tunnel list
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
  -h, --help                 help for tunnel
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
* [pb tunnel access](pb_tunnel_access.md)	 - Show or change who can open this tunnel
* [pb tunnel address](pb_tunnel_address.md)	 - Change a tunnel's public address
* [pb tunnel create](pb_tunnel_create.md)	 - Create a tunnel
* [pb tunnel delete](pb_tunnel_delete.md)	 - Delete endpoints and routes while preserving user DNS records
* [pb tunnel doctor](pb_tunnel_doctor.md)	 - Diagnose tunnel health
* [pb tunnel domain](pb_tunnel_domain.md)	 - Serve a tunnel at hostnames under your workspace's domains
* [pb tunnel extend](pb_tunnel_extend.md)	 - Move a tunnel's time limit to now plus --ttl
* [pb tunnel inspect](pb_tunnel_inspect.md)	 - Show daemon-local HTTP captures
* [pb tunnel ip-rules](pb_tunnel_ip-rules.md)	 - Show or set which client addresses may open this tunnel
* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in
* [pb tunnel list](pb_tunnel_list.md)	 - List tunnels
* [pb tunnel logs](pb_tunnel_logs.md)	 - Show tunnel logs
* [pb tunnel make-permanent](pb_tunnel_make-permanent.md)	 - Keep a temporary tunnel: same link, no time limit
* [pb tunnel pause](pb_tunnel_pause.md)	 - Pause new traffic while preserving tunnel identity and configuration
* [pb tunnel policy](pb_tunnel_policy.md)	 - Manage permission to activate a private port on demand
* [pb tunnel rename](pb_tunnel_rename.md)	 - Rename a tunnel
* [pb tunnel replay](pb_tunnel_replay.md)	 - Send one captured HTTP request again, as it was or edited
* [pb tunnel resume](pb_tunnel_resume.md)	 - Resume new traffic for a preserved tunnel
* [pb tunnel route](pb_tunnel_route.md)	 - Manage tunnel routes
* [pb tunnel show](pb_tunnel_show.md)	 - Show a tunnel
* [pb tunnel status](pb_tunnel_status.md)	 - Show tunnel health

