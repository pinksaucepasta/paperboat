## pb tunnel create

Create a durable tunnel

### Synopsis

Create a durable tunnel that serves a service on this machine. The machine must be enrolled
first (pb pair). Give the tunnel a name of 1 to 63 letters, digits, ".", "_" or "-",
not starting with punctuation, then what it serves: a local port, or an origin URL (http,
https, h2c, tcp, udp or unix). --port and --from say the same as flags, and --udp shares a local
UDP port. Without a name one is made up; without anything, a terminal opens the share screen.

A UDP tunnel (a game server, WireGuard, HTTP/3, VoIP, DNS) gets a host name and a port that anyone
can send to without pb. A few services, such as DNS on port 53 or Memcached, are often abused to
flood other people: pb asks once before it shares one, and --yes answers it.

A tunnel is public unless your workspace's policy sets another default (default_access). On the
Free plan browser visitors of a public tunnel sign in: you, and the people you add; APIs and
webhooks pass. --public, --private (only you) and --team (teammates you grant) choose for this
tunnel, --allow adds people by email, and pb tunnel access changes it later. --ttl sets how long the
link stays up; without it the tunnel stays until you delete it, and pb tunnel extend moves the end later.
--domain serves it at a verified custom domain too. --host-header sends a different Host to the app, for
servers that allow-list one (a bare name without a port).

A change returns once the request is accepted, and the tunnel may still be connecting. Pass
--wait to wait (at most --timeout, default 2m, 1s to 10m) until it finishes, or check pb tunnel
status.

JSON output is supported with --json.

```
pb tunnel create [name] [port|url] [flags]
```

### Examples

```
  pb tunnel create web 8080
  pb tunnel create api http://127.0.0.1:9000 --private
  pb tunnel create docs 3000 --domain docs.example.com --wait
  pb tunnel create temp 8080 --ttl 24h
  pb tunnel create minecraft --udp 19132
```

### Options

```
      --public               let anyone with the link open it (on Free, browser visitors sign in)
      --private              only you can open it
      --team                 teammates you grant access can open it
      --allow strings        let these people open it too, after signing in: email addresses or *@domain (comma-separated or repeatable; implies --private)
      --ttl duration         how long the link stays up, such as 30m or 24h; without it, until you stop or delete it
      --domain strings       serve it at this verified custom domain too (repeatable)
      --host-header string   send this Host to the app instead of the public host (http, https, h2c targets; for dev servers with a host allow-list)
      --port int             local TCP port to serve (or use --from)
      --region string        your own edges only: the region (id or exact name) a public TCP or UDP tunnel comes in on (default: the workspace's primary region)
      --udp int              local UDP port to serve, such as a game server's
      --from string          origin URL: http, https, h2c, tcp, udp or unix (instead of --port)
      --yes                  do not ask for confirmation
      --wait                 wait for the operation to reach a terminal state
      --timeout duration     maximum time to wait for operation completion (default 2m0s)
      --json                 print canonical JSON
  -h, --help                 help for create
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a port on an address that stays the same

