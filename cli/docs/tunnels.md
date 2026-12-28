# Tunnels

A tunnel gives something on your machine an address. `pb tunnel 3000` is the quick way: a
tunnel that ends by itself, normally with the terminal it runs in. `pb tunnel create` makes one
that stays, through connector, network, service, and host restarts. Both keep one stable
endpoint while their live connector or edge assignment changes.

To give someone a file or a folder instead of an app, use `pb share <path>`: see [pb share](cli/pb_share.md).

## Share a port for a while

Expose a local port, URL, or Unix socket:

```console
pb tunnel 3000
pb tunnel http://127.0.0.1:8080
pb tunnel unix:///tmp/app.sock
```

Human output shows preparation immediately. The tunnel is published even when
nothing answers on the port yet, as from the console: the command prints
"Nothing answers on port N yet; the tunnel shows 'App not responding' until your
app starts", the address answers "App not responding", and it serves the app
within seconds of the app starting. Only invalid input (a bad port or target, a
tunnel the account may not create) is refused. It waits for authenticated edge
readiness before printing the managed URL. A readiness timeout includes the last
observed state. `--json` omits progress messages.
Keep it running in the foreground. Ctrl+C stops the owner session and
withdraws the tunnel, and it is not restored after reboot. To keep it, add `--background`, or use
`pb tunnel create`.

Set an optional maximum lifetime, request account-private access, or attach
custom domains:

```console
pb tunnel 3000 --ttl 2h
pb tunnel 3000 --background --ttl 1h
pb tunnel 3000 --private
pb tunnel 3000 --domain demo.example.com
pb tunnel 3000 --json
```

Background mode transfers ownership to the running daemon before returning. It
runs until `pb tunnel delete` (or its `--ttl`, at most 24 hours) or until the computer restarts.
It keeps the same URL through a restart of the daemon or the host service (an update restarts
it); after a reboot the tunnel is released. Use `pb tunnel create` for something
permanent, or `pb tunnel make-permanent <tunnel> [--name NAME]` to turn this one into it: the
address, who can open it, IP rules, custom domains and team sharing stay, and only the time limit goes. A
`pb tunnel 3000` still running in a terminal then ends cleanly and says the link stays up. A shared file cannot be
made permanent.
`--public`, `--private`, `--team`, `--allow`, `--ttl`, `--domain` and `--host-header` mean the same for
`pb tunnel <port>` and `pb tunnel create`. `--domain` is repeatable.
The managed Paperboat URL becomes usable as soon as
the tunnel is ready; a custom alias must be under a verified workspace domain (`pb domain add`) and
is ready once its certificate copy reaches the edges. Wildcards match one label only.

Every other command is the same for both kinds. A temporary tunnel is deleted without a question:

```console
pb tunnel list
pb tunnel show <tunnel>
pb tunnel make-permanent <tunnel>
pb tunnel delete <tunnel>
```

## Private tunnels

Private browser traffic follows one path:

```text
browser -> hostd-owned PAC/system proxy -> authenticated carrier -> edge -> origin
```

The stable Paperboat host runtime installs and owns a narrow local proxy rule
for Paperboat private hostnames. Untrusted network PAC or WPAD remains rejected.
The browser sends no Paperboat cookie, access token, proof header, redirect, or
login callback. If the local runtime is not installed, running, signed in, or
authorized, the private URL cannot work.

Private failures are deliberate: `401 Unauthorized` means the current machine
session is missing or invalid, `403 Forbidden` means the authenticated machine
is denied or revoked for that route, and `503 Service Unavailable` means hostd,
the carrier, edge binding, or authorization authority is temporarily
unavailable. Responses do not reveal another account's resource.

## Share a private tunnel by email

`--allow` lets named people open a private web tunnel in a browser, after
they sign in to Paperboat with a verified email address. You can always open it yourself.

```console
pb tunnel 3000 --allow ana@example.com,*@company.com
pb tunnel create api --port 8080 --allow ana@example.com --allow '*@company.com'
```

- An entry is an email address or `*@domain`. `*@company.com` admits every address at exactly
  `company.com`, not at `dev.company.com`. A bare `*` or a domain without a dot is refused, and
  a list holds up to 100 entries. Quote `*` so your shell does not expand it.
- `--allow` implies `--private`, so the address is never public. The resource is created
  private and the list is saved next. If saving fails, nobody is let in by the list: `pb tunnel <port>` ends
  the tunnel, and `pb tunnel create` keeps the tunnel and tells you how to retry.
- On a team's tunnel (or one on a team machine), a listed person also needs the
  team's access to it. The list only narrows.
- The list covers browser access. `pb access` from a machine stays with your own account.
- The list is the tunnel's: it holds for every hostname and path of it, also one you add later.
- Change the list later with `pb tunnel access`, or under **People I choose** on the tunnel's page in the
  console. Saving signs everyone out, so removed people lose access. Naming `private`, `team` or `public` ends
  the access of everyone on it.
- `--allow` cannot be used with `--team` or for a TCP tunnel.

## Let a script or a webhook in

A link that is not open to anyone needs a sign-in, for its pages, its API and its WebSockets alike. A script or a
webhook sender can't sign in, so give it an access key:

```sh
pb tunnel key create api "GitHub webhook"
curl -H 'Paperboat-Access-Token: <key>' https://<address>/hook
```

- You see the key once. It lasts until you delete it: `pb tunnel key list api`, `pb tunnel key delete api "GitHub webhook"`.
- A sender that can't set a header takes the key in its link: `https://<address>/hook?paperboat-access-token=<key>`.
  Paperboat removes the key from the header and the link before your app sees the request.
- A key in the header opens everything, pages too. A key in the link never opens a page in a browser: a person still
  signs in.
- A deleted key is refused within 10 seconds.
- A tunnel has at most 10 keys. A key stops working when the tunnel is
  deleted, or when whoever made it can no longer manage the tunnel.

## Create a durable tunnel

Create from a port or origin URL. `--wait` waits for the operation to become
terminal and `--json` returns the canonical resource projection.

```console
pb tunnel create api --port 8080 --wait
pb tunnel create api --from https://127.0.0.1:8443 --private --wait
pb tunnel create api --port 8080 --domain api.example.com --wait --json
```

A tunnel's public address is generated for you from the name generator (three
readable words and four digits under the deployment's public base domain, for example
`calm-summer-beach-3476.pprbt.app`). It stays the same until you change it with `pb tunnel address`, and never
derives from the name you type. The name is only a label: `pb tunnel rename api web-api`
changes it without touching the address, names need not be unique, and `pb tunnel list`
and `pb tunnel show` print the address next to the name. To pick the address itself,
run `pb tunnel address api helloworld`: the first label becomes `helloworld` under the
same base domain, the new address is published first and the old one stops working once every
edge serves the new one (it stays reserved to the tunnel for a day), a name another tunnel
uses or a reserved name is refused, and changes are rate limited. The address of a
tunnel that ends by itself cannot be changed. To serve from your own address, attach a custom domain (below).

Inspect the durable resource and live health:

```console
pb tunnel list
pb tunnel show api
pb tunnel status api
pb tunnel status api --watch
pb tunnel logs api --follow
```

When a tunnel is not serving, `pb tunnel status`, `pb tunnel logs` and `pb tunnel doctor`
name the failing step and what to do about it; `--json` carries the code in
`overall_code`. For an unreachable app `overall_code` is `origin_unreachable` and the reason
(`origin_refused`, `origin_timeout`, `origin_unreachable` or `origin_tls`) is
`dimensions.origin.code`. The codes are:

| Code | Meaning | What to do |
|---|---|---|
| `connector_offline` | The host that runs the tunnel is off or its service is stopped | Make sure the machine is on (`pb ls`) and run `pb doctor` on it; the tunnel reconnects by itself |
| `edge_unavailable` | The host is connected but no edge is ready | Nothing to change; if it lasts several minutes run `pb tunnel doctor` and send the support reference |
| `region_down` | No edge serves in the region a TCP or UDP tunnel comes in on, or your own edge there does not answer from the internet | The tunnel comes back by itself, with the same port, when the region does. If the edge is your own, check that it is on and its ports are open (`pbh doctor`). If its last own edge was removed, add an edge in that region or make the tunnel again in another one |
| `address_pending` | The public address of your server in a TCP or UDP tunnel's region is being checked | It appears by itself; if not, run `pbh doctor` on the server |
| `dns_pending` | The hostname's domain is not verified yet | Add the records from `pb domain show <domain>`, then `pb domain verify <domain>` |
| `certificate_pending` | The certificate is still being issued | Wait; issuance starts after DNS is verified (`pb tunnel domain list`) |
| `origin_refused` | The app is not listening on the route's port | Start it, or fix the port with `pb tunnel route update`; the tunnel recovers within seconds |
| `origin_timeout` | The app is running but did not answer in time | Check that it is healthy and not behind a firewall |
| `origin_unreachable` | The host cannot reach the route's address | Check the address with `pb tunnel route list` |
| `origin_tls` | The app's TLS certificate was not accepted | Trust it with the route's custom CA setting, or use an http origin |
| `route_unavailable` | The edge rejected the route | Fix the origin address with `pb tunnel route update` |
| `bandwidth_throttled` | The workspace used its fair-use bandwidth, so public traffic is slowed (never stopped) | Add bandwidth or change plan on the Billing page, or wait for the next billing date; full speed returns then |

An empty `pb tunnel logs` is not left unexplained: it prints the tunnel's current state and
what to do about it.

Pausing withdraws new traffic without deleting the tunnel. Resuming reconciles
the saved desired state. Deleting is an explicit destructive operation.

```console
pb tunnel pause api --wait
pb tunnel resume api --wait
pb tunnel delete api --wait
```

Deleting and other destructive tunnel changes first show their effect and a confirmation
command. Run the displayed command within five minutes to proceed.

## Routes and origins

A tunnel can have multiple HTTP, public TCP, public UDP, TLS pass-through, or private TCP routes:

```console
pb tunnel route add api --name web --to http://127.0.0.1:3000 --domain api.example.com --path / --wait
pb tunnel route add api --name database --to 127.0.0.1:5432 --protocol tcp --wait
pb tunnel route add api --name voice --to udp://127.0.0.1:9987 --wait
pb tunnel route add api --name secure --to 127.0.0.1:8443 --protocol tls --wait
pb tunnel route add api --name database --to 127.0.0.1:5432 --protocol tcp_private --wait
pb tunnel route list api
```

HTTP routes preserve the public `Host` by default. Origin host-header rewrite,
TLS server name, verification mode, trusted CA, client credential reference,
timeouts, priority, and stream limits are independent route settings.

`--tls-ca <file>` trusts one CA for the route (the PEM file is checked and
stored with the route; only that CA is trusted, not the system roots).

An https origin on `localhost` or an IP address is sent the public hostname as
TLS server name, so Caddy, Traefik and nginx pick the right site. For an origin
with a self-signed certificate (a NAS, Proxmox), `--tls-verification pinned`
shows the certificate it presents and pins it; `--tls-pin sha256:<hex>` pins it
without asking. If the certificate changes, the route is refused until you
re-pin it. `--tls-verification insecure` turns checks off; for an origin that
is not on the machine itself, tunnel status warns while it is set.

Change or remove a route with `pb tunnel route update api web ...` and
`pb tunnel route remove api web --wait`; the tunnel stays.

Exact hosts beat one-label wildcards. Within one host, the longest path prefix
then route priority wins. A public `tcp` route reserves a stable managed-hostname
port and carries opaque bytes; the application supplies its own authentication and
optional TLS. Public `tcp` and `udp` routes come in on one region, named in the address
(`<region>.<domain>:<port>`): your workspace's primary region, for the tunnel's whole life. The
port is the one your service listens on when the region has it free (10000-59999), else another. With your own edges picked by hand, `--region <id or name>` picks one of those two regions when the first such route is made, and the address is
`<region>.<your domain>:<port>` while your domain has the region's DNS record (`pb domain show` lists it), else your server's
IP address and the port, which keeps working. `--domain` is for websites. It has no HTTP path and does not use Paperboat's private-access helper.
Public `tcp` and `udp` routes need Pro (Pro 10 of each, Team 10 of each per paid seat; a self-hosted tunnel
edge is not limited). On Free, use a `tcp_private` route and `pb access tunnel` (see Private TCP).
A `tls` route is TLS pass-through: the edge reads only the TLS ClientHello, picks the route by
the server name (SNI) the client sends, and forwards the encrypted bytes unchanged. Your origin
presents its own certificate and ends TLS, so Paperboat cannot read the traffic or add its own login
to it, and it issues no certificate for the route; authentication (including client certificates)
is up to your application. Clients connect on the standard HTTPS port 443 of the tunnel's managed
hostname, with no extra port. The origin is `host:port` (`tcp://`), without `--domain` or `--path`.
Serve it at your own hostname with `pb tunnel domain add <tunnel> <hostname> --route <route>`, after
the domain is verified; wildcards are not supported. A hostname is either HTTPS or TLS pass-through,
never both. Clients must send a server name: raw TCP, STARTTLS and UDP/QUIC pass-through are not
supported.

### UDP

`pb tunnel create minecraft --udp 19132` gives a UDP service (a game server, WireGuard, HTTP/3, voice,
DNS) a host name and a port. `--tcp 25565 --udp 25565` serves both on one tunnel, at one address and one port number;
Anyone can send to it without pb; the application supplies its own
authentication. A `tcp` and a `udp` route of one tunnel always share one public port number.

- Packets of up to 9,000 bytes pass whole, in both directions, and a lost packet does not hold up the others.
- Each client reaches your service from its own local port, which stays the same through reconnects of the
  machine and restarts of the edge. A client that is silent for 5 minutes is forgotten (`--idle-timeout`).
- Your service sees 127.0.0.1. `--proxy-protocol first` (or `every`) on the route puts a PROXY protocol v2
  header with the client's address before its first packet (or every packet).
- `pb tunnel ip-rules` allows or refuses addresses. `pb tunnel status` says when the edge refused packets, and
  when the machine's network blocks UDP: the tunnel then works over TCP, slower.
- Some UDP services are often abused to flood other people (DNS on port 53, NTP, Memcached and others): pb asks
  once before it shares one, and `--yes` answers. Until a client proves that it receives the replies, any
  service sends it only a small multiple of what it sent, and at most 256 KB/s. QUIC, WireGuard, games and calls
  prove it with their first packets; a service that only streams to a client that never answers stays at that pace.
- On your own edge, test from another computer: the edge ignores packets that come from its own network address.

A `tcp_private` route has no public listener or HTTP hostname/path matcher and never
enters the public route table.

### Header and URL rules on a route

An http route can carry a few rules that the Paperboat edge applies before a request reaches your app: request and response
header changes, one path-prefix rewrite and redirects. They are stored with the route and travel with it.

```sh
pb tunnel route update api web \
  --request-header 'set:X-Env=prod' --request-header 'remove:X-Debug' \
  --response-header 'add:X-Served-By=paperboat' \
  --rewrite-path '/api -> /v1' \
  --redirect '/old -> 308:/new' --redirect '/docs -> 301:https://example.com/help'
```

- Headers: `set` replaces, `add` appends, `remove` deletes; at most 8 per direction, names of letters, digits and `-_.`,
  values up to 4096 bytes without line breaks.
- `--rewrite-path '/from -> /to'` changes the path the app sees; it matches whole segments (`/api` covers `/api/x`, not `/apix`)
  and does not apply to WebSocket handshakes.
- `--redirect '/from -> [301|302|307|308:]target'` answers at the edge without calling your app (302 when no status is given);
  the target is a path or an `https://` URL, what follows the prefix and the query are kept; at most 4, longest prefix first.
- The edge keeps what it owns: rules cannot name `Forwarded`, `X-Forwarded-*`, `X-Real-IP`, `Host`, `Cookie`, `Set-Cookie`,
  `Authorization`, `X-Paperboat-*`, `Paperboat-*` (including the signed visitor assertion), connection headers, `Alt-Svc` or the
  security headers it sets (use `--host-header` for the Host the app sees).
- On update each list is replaced as a whole and the route's other rules stay; `--clear-request-headers`,
  `--clear-response-headers`, `--clear-rewrite-path` and `--clear-redirects` remove one. Tunnels that end by themselves and TCP/TLS routes take no rules.

## Apps and proxies behind a tunnel

Paperboat serves the public name over HTTPS and tells the origin so. Every
request carries headers the edge sets itself (anything the visitor sent under
these names is dropped first): `X-Forwarded-Proto: https`, `X-Forwarded-Host`
(the public name), `X-Forwarded-Port: 443`, `X-Forwarded-For` and `X-Real-IP`
(the visitor's address, one value), and `Forwarded`. The request arrives from
loopback, which most frameworks already trust, so redirects, absolute URLs,
`Secure` cookies and CSRF origin checks work without changes.

When a reverse proxy sits in front of your app, it decides what the app sees:

| Proxy | Settings |
|---|---|
| nginx | `proxy_set_header X-Forwarded-Proto $http_x_forwarded_proto;` (not `$scheme`, which says `http`); `set_real_ip_from 127.0.0.1; real_ip_header X-Forwarded-For;` for the visitor's address; `proxy_buffering off;` so streamed responses (SSE, AI tokens) are not held back; `client_max_body_size` at least your upload size (nginx refuses bodies over 1 MiB by default) |
| Caddy | `trusted_proxies static 127.0.0.1/32 ::1/128` in the global `servers` block; serve the site as `http://name` or use `auto_https disable_redirects` on the port the tunnel uses |
| Traefik | `entryPoints.<name>.forwardedHeaders.trustedIPs=127.0.0.1/32,::1/128` (add the Docker bridge if Traefik runs in a container); put the HTTP-to-HTTPS redirect only on entrypoints the tunnel does not use |
| Apache | `RemoteIPHeader X-Forwarded-For` with `RemoteIPInternalProxy 127.0.0.1`; `SetEnvIf X-Forwarded-Proto https HTTPS=on` and guard `RewriteCond %{HTTPS} off` redirects with it; `Proxy100Continue Off` when the app behind it does not answer `Expect: 100-continue` (HTTP/1.0 servers), or uploads fail with 503 |

On a team or private route the app also learns who is visiting:
`Paperboat-Visitor-Assertion` carries a JWT (`typ` `paperboat-visitor+jwt`,
EdDSA) signed by the Paperboat server, with `sub` (the visitor's account),
`email`, `name`, `team_id` for team routes, `aud` (the route's public hostname), and a
lifetime of at most five minutes. Verify it against the keys the server
publishes at `/.well-known/jwks.json` on its API address, and check `aud` and
`exp`. Public routes never carry it, and a visitor cannot send their own.
An app that listens on `127.0.0.1` only can read the same facts without checking
a signature: `Paperboat-User-Id`, `Paperboat-User-Email` and `Paperboat-User-Name`,
as over private access ([who is connecting](cli.md#who-is-connecting)). Do not
trust them when the same app is also behind a TCP or TLS pass-through tunnel:
those carry the visitor's bytes unread, so a visitor can write any header.

Without the trusted-proxy line the proxy replaces the visitor's address with
its own, so the app sees every visitor as one address; scheme and host still
arrive. If the proxy's own port 80 redirects to HTTPS, point the route at the
proxy's HTTPS port instead (`--to https://localhost:443`).

Your origin does not need a public certificate: Paperboat holds the certificate
for the public name. Behind a tunnel the origin cannot get one by HTTP-01 or
TLS-ALPN-01 either, because Paperboat answers for the name (an ACME request for
it gets a 404 that says so). Pick one:

| Origin | Route |
|---|---|
| Plain HTTP (simplest) | `--to http://localhost:80` |
| Caddy `tls internal`, or an origin with its own private CA | `--to https://localhost:443 --tls-ca <root.crt>`: trust Caddy's root, which Caddy logs at startup (in Docker `/data/caddy/pki/authorities/local/root.crt`). Do not pin it: Caddy renews its internal certificate every 12 hours with a new key |
| A long-lived self-signed certificate (NAS, Proxmox, router) | `--tls-verification pinned` |
| Any local certificate, when you just want it to work | `--tls-verification insecure`, only for an origin on the same machine; for any other origin tunnel status warns |
| A real certificate from a DNS-01 challenge | the default verification |

## Custom domains, DNS, and TLS

Add a domain you control to the workspace once, add the DNS records it prints,
and wait until it is verified:

```console
pb domain add dev.example.com
pb domain verify dev.example.com
pb domain list
```

The records look like this (the hash is fixed for your workspace and domain):

```text
_acme-challenge.dev.example.com  CNAME  dev.example.com.<hash>.<challenge zone>
*.dev.example.com                CNAME  own-<32 hex>.<target base domain>
dev.example.com                  ALIAS/ANAME  own-<32 hex>.<target base domain>   (only to serve dev.example.com itself)
```

The `_acme-challenge` CNAME proves you control the domain and lets Paperboat
issue one certificate for the domain and every name one level under it. The
`*.dev.example.com` record points at your workspace's one `own-<32 hex>.<target base domain>`
name (under `tunnel.target_base_domain`, default `targets.<domain>`) on Paperboat's edges and on your own edges alike (with no A or AAAA records
for your domain), so switching between them does not change your DNS records.
Edges route by the visitor's hostname. A root domain cannot have a CNAME: add the root record as ALIAS, ANAME
or flattened CNAME. If your DNS provider refuses this for `@`, use
`www.dev.example.com` and forward `dev.example.com` to it, or move the domain's
DNS to a provider that allows it. The check asks your domain's own name servers
and says what it found, including a plain CNAME at the root, which opens but
breaks the domain's e-mail and other records. An AAAA record left from an
earlier host sends visitors with IPv6 there: remove it. After that, any
tunnel can use a name under the domain with no DNS step of its own:

```console
pb tunnel domain add api api.dev.example.com --route web
pb tunnel domain list api
pb tunnel domain remove api api.dev.example.com --wait
pb domain remove dev.example.com
```

A domain in use cannot be removed; `pb domain show` lists what uses it. Team
domains are added and removed by team owners and admins.

Paperboat keeps the previous valid certificate active until ownership,
issuance, and distribution to every captured edge generation succeed. Removing
a binding never deletes user-owned DNS records.

## Private TCP

Open a literal-loopback listener through the stable runtime:

```console
pb access tunnel api --listen 127.0.0.1:0
pb access tunnel database --listen 127.0.0.1:0 --json
```

The listener accepts only local connections. Each accepted connection obtains
a fresh short-lived grant and opens a native peer stream bound to the current
machine access session and exact route and target generations. The host checks
current desired state before dialing the exact origin; pause, deletion,
revocation, expiry, or a generation change closes active access. Closing the
command closes the local listener; it does not change the durable route.

Native private HTTP keeps the existing loopback PAC/CONNECT experience but
uses a dedicated tunnel-class Paperboat QUIC session. The session is admitted
for the current machine-access grant and then owned exclusively by HTTP/3; the
CONNECT request carries the exact signed tunnel route and target
binding. Paperboat revalidates current state before dialing the literal-loopback
origin. A broken request is not replayed: the next browser connection obtains a
fresh grant and session. This native path never enters `paperboat-edge` and
does not silently fall back to the edge-decrypted browser path.

## Diagnostics and support

Run bounded diagnostics before changing state:

```console
pb tunnel doctor api
pb tunnel doctor api --json
```

The result covers service, connector, generation, origin, DNS, certificate,
private access, update, and rollback health without returning credentials.
Preview the support-bundle manifest before upload and remove any unexpected
private hostname, path, header, payload, or local address.

For recovery procedures, see
[`runbooks-tunnels.md`](runbooks-tunnels.md).

### Inspecting requests

`pb tunnel inspect` and the console's Requests page show the requests the machine captured, as
sent, cookies and tokens included. **Whoever may inspect and replay can act as the captured visitor on your service**:
give that right only to people you trust with your visitors' sessions. Captures stay in the machine's memory for at
most 24 hours, and capture is off until you turn it on.

### On-demand private/team ports

Approve a port once, then use its reserved URL while the policy is valid:

```sh
pb tunnel policy allow <machine-id> 3000 --expires 8h
pb tunnel policy get <policy-id>
pb tunnel policy allow <machine-id> 3000 --id <policy-id> --generation 1 --expires 24h
pb tunnel policy revoke <policy-id> --generation 2
```

Sharing follows replacement applications at the same authorized port. Paperboat
connects to an already-running service; it does not start an application or wake
the machine. Use `--access team` only with an owner-issued team policy binding and
resource grant. Default access is private. Commands support `--json`.

Concurrent authorized visits share one activation. Idle forwarding closes after
five minutes without requests or streams, while the reserved name remains. Each
activation lasts at most eight hours, shortened by policy and authorization
expiry; streams last at most one hour. Revocation ends permission and permanently
tombstones the name. Re-enrollment requires explicit owner reapproval.

Production browser access remains subject to the managed hostname isolation gate;
reserving a policy does not bypass that requirement.
