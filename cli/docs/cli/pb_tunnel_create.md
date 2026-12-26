## pb tunnel create

Create a tunnel

### Synopsis

Create a tunnel that serves a service on this machine. The machine must be enrolled
first (pb pair). Give the tunnel a name of 1 to 63 letters, digits, ".", "_" or "-",
not starting with punctuation, then what it serves: a local port, or an origin URL (http,
https, h2c, tcp, udp or unix). --port and --from say the same as flags. Without a name one is made
up; without anything, a terminal opens the share screen.

--tcp shares a local port as raw TCP (a database, SSH), --udp a UDP one (WireGuard, VoIP, DNS), and
the two together make one tunnel for a service that needs both, such as many game servers: one
address and one public port, which stays the same as long as the tunnel exists. Anyone can reach a
public one without pb; a --private TCP tunnel is opened with pb access tunnel. A few services, such
as DNS on port 53 or Memcached, are often abused to flood other people: pb asks once before it shares
one, and --yes answers it.

A tunnel is public unless your workspace's policy sets another default (default_access). On the
Free plan a public tunnel is open only to you and the people you add, who sign in. --public,
--private (only you) and --team (teammates you grant) choose for this
tunnel, --allow adds people by email, and pb tunnel access changes it later. --ttl sets how long the
link stays up; without it the tunnel stays until you delete it, and pb tunnel extend moves the end later.
--subdomain chooses the name a web address starts with; without it the address is random. --domain
serves a web app at a name under your own verified domain too. A TCP or UDP tunnel has one address: its
region and a port, or on your own edges your domain's name for the region, else the server's IP address.
--host-header sends a different Host to the app, for servers that allow-list one (a bare name without a
port). Plan limits apply only on a server with plans.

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
  pb tunnel create shop 3000 --subdomain my-shop
  pb tunnel create minecraft --tcp 25565 --udp 25565
  pb tunnel create db --tcp 5432 --private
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
      --port int             local port of the web app to serve (or use --from)
      --tcp int              local port to serve as raw TCP, such as a database's
      --udp int              local UDP port to serve, such as a game server's; with --tcp, both at one address and port
      --region string        your own edges only: the region (id or exact name) a public TCP or UDP tunnel comes in on (default: the workspace's primary region)
      --from string          origin URL: http, https, h2c, tcp, udp or unix (instead of --port)
      --subdomain string     web apps: the name the address starts with, instead of a random one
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

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

