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
  ([`../shared/derpquic/authority.go`](../shared/derpquic/authority.go)). The relay reports to the server every few seconds and learns what was revoked. Without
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
go run ./tools/metric-schema -write docs/metrics.json    # rewrite the metric list after a metric changes
```

The carriers are in `shared/`: `go test -race ./derpquic` there uses real TLS, QUIC and WebSocket peers, including a
path through an HTTP proxy, expiry, revocation, restart and fallback. `tools/ci/job.sh relay` at the repository root
is CI's whole check.

## Settings

The command takes flags only, there is no settings file: `paperboat-relay -help` lists them
(`cmd/paperboat-relay/main.go`). On a node, `pbh` writes them.

The `--health-address` listener (loopback) serves `/readyz` and `/metrics`; [`docs/metrics.json`](docs/metrics.json)
lists the numbers the relay sends with its error reports.

## Layout

| Path | What |
|---|---|
| `cmd/paperboat-relay/` | the relay command |
| `internal/reportcause/` | error report causes |
| `docs/` | the metric list |
| `tools/` | the metric list generator |
| `deploy/` | the container image |

The protocol both ends speak is in `shared/`: `derpquic/`, `nodetls/` and `nodelifecycle/`.

## Licence

MIT, see [LICENSE](LICENSE).
