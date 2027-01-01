# relay

## What it is

The Paperboat relay, which carries the connection between two machines when they cannot reach each other directly.
It forwards encrypted WireGuard packets it cannot read, and only between peers the server has authorized.

## How it works

```
machine A ── QUIC or WebSocket ── relay ── relay mesh ── relay ── machine B
                                    │
                                    └── control plane: identity, grants, health, capacity, drain
```

- **Carriers.** DERP over QUIC, with DERP over WebSocket (TCP) where UDP does not get through. The listeners are
  private transport, not public web ingress.
- **Authority.** A peer shows a signed grant that is bound to its TLS certificate and expires
  (`derpquic/authority.go`). The relay reports to the server every few seconds and learns what was revoked. Without
  the server its lease runs out and it closes its connections.
- **Mesh.** Peers connected to different Paperboat relays are joined by links between the relays. The relay that
  delivers a packet checks the sender's grant itself, and a packet is never forwarded twice. Self-hosted relays have
  no mesh.
- **Limits.** There is no connection limit. Bandwidth is shared fairly per connection and per account.

## Run it

People run a relay as a node that [`pbh`](../helper/README.md) installs. To build the command from `relay/`:

```sh
go build -o build/paperboat-relay ./cmd/paperboat-relay
build/paperboat-relay -help
```

It needs a node the server knows: its ID and generation, the server's address and signing keys, a credential, a TLS
certificate and a state file. `make dev` at the repository root runs a node with all of it.

## Test it

From `relay/`:

```sh
go test ./...
go test -race ./derpquic
```

The carrier tests use real TLS, QUIC and WebSocket peers, including a path through an HTTP proxy, expiry,
revocation, restart and fallback.

## Settings

The command takes flags only: `paperboat-relay -help` lists them (`cmd/paperboat-relay/main.go`). On a node, `pbh`
writes them.

## Layout

| Path | What |
|---|---|
| `cmd/paperboat-relay/` | the relay command |
| `cmd/paperboat-dev-node/` | the node of `make dev`: one edge and one relay |
| `derpquic/` | carriers, authority and the mesh |
| `nodelifecycle/` | registration, health and drain with the server |
| `nodetls/` | the pinned certificate a relay is known by |
| `selfhost/` | runs a node's relay and edge on your own machine |
| `reportcause/` | error report causes |
| `tools/` | load generator for capacity runs |
| `deploy/` | the container image |

## Licence

MIT, see [LICENSE](LICENSE).
