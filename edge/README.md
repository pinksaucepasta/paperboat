# edge

## What it is

The Paperboat tunnel edge, which serves tunnels to browsers and other clients. It terminates public HTTPS,
passes requests to the machine behind each tunnel and counts usage.

## How it works

```
visitor ── 443 ──> edge ── carrier (QUIC or TCP) ──> machine ──> your app
                    │
                    └── control plane: routes, certificates, admission, usage, drain
```

- A machine opens the carrier to the edge, so nothing has to be opened on the machine's network. The edge accepts only
  connectors the server admitted.
- HTTPS and TLS pass-through share port 443. HTTPS ends at the edge; pass-through keeps the origin's certificate and
  the bytes stay encrypted. A hostname has one of the two. Plain HTTP redirects to HTTPS.
- Private HTTP arrives over an authorized connector stream and goes to a loopback TLS listener.
- A visitor who reaches a node that does not hold the carrier is passed on, as raw bytes, to the node that does.
- A new process takes over the sockets and certificates of a running one, which then drains.

## Run it

People run an edge as a node that [`pbh`](../helper/README.md) installs, and `make dev` at the repository root runs
one. By hand:

```sh
make build
bin/paperboat-edge --node-id <id> --deployment-config /abs/path/deployment.json
```

A node that forwards for other nodes listens on every public TCP tunnel port, so give it a high file limit
(`LimitNOFILE=1048576`).

## Test it

From `edge/`:

```sh
make test               # unit tests
make check              # toolchain, dependency pins, source rules, metrics, format, vet, tests and build
make metrics-generate   # rewrite docs/metrics.json after a metric changes
```

`quic-go` and `realclientip-go` are pinned. To upgrade one, read its release notes, change `go.mod` and
`tools/verify-dependencies.sh` together and run the race tests of the carrier, control, ingress and runtime packages.

## Settings

`--node-id` and `--deployment-config` are required; `-help` lists the other flags. The deployment file names the
server, credentials, certificates, listeners, names and limits;
[`deploy/deployment.example.json`](deploy/deployment.example.json) shows it. It is strict: an unknown field, a
relative path or a missing listener stops startup.

The `--health-address` listener (loopback) serves `/livez`, `/readyz`, `/diagnostics` and `/metrics`;
[`docs/metrics.json`](docs/metrics.json) lists the metrics.

## Layout

| Path | What |
|---|---|
| `cmd/paperboat-edge/` | the command |
| `internal/edgehttp/` | HTTPS and HTTP/3 ingress |
| `internal/datacarrier/`, `internal/admission/` | the machines' carriers and who may open them |
| `internal/route/` | which hostname goes to which machine |
| `internal/forward/`, `internal/quicforward/` | forwarding between nodes and over QUIC |
| `internal/tlscert/` | certificates |
| `internal/control/` | the control plane connection |
| `internal/usage/` | usage accounting |
| `internal/handover/`, `internal/runtime/` | startup, drain and replacing a running edge |
| `tools/` | load, conformance and metrics tools |

## Licence

MIT, see [LICENSE](LICENSE).
