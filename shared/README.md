# shared

## What it is

Go packages used by more than one Paperboat module: wire protocols, peer identity and transport, policy, recipes
and common helpers. It is a library for `cli`, `server`, `relay`, `edge` and `helper`, with no command of its own.

## How it works

Each directory is one small package with its tests beside it. The other modules use the checked-out copy through a
`replace` line in their `go.mod`, so a change here and in its users goes into one commit.

```
cli   server   relay   edge   helper
  └──────┴───────┼───────┴──────┘
              shared
```

- A package belongs here only if two modules use it.
- A message two modules exchange is defined here once. Readers of server answers ignore unknown fields
  (`wirejson/`); signed claims stay exact.
- Fixtures that tests of several modules read are in [`testdata/contracts`](testdata/contracts/README.md).

## Run it

There is nothing to start. Build and run the module that uses the package.

## Test it

From `shared/`:

```sh
go vet ./...
go test ./...
```

A change here can break any module that imports it: run their tests too.

## Settings

None. The code takes its values from the caller.

## Layout

| Path | What |
|---|---|
| `client/` | how clients find the server, call it and keep a session |
| `connectorprotocol/`, `tunnelv1/` | the protocol between a machine and the tunnel edge, and the tunnel model |
| `peernetwork/`, `peertransport/`, `peeridentity/` | direct and relayed connections between machines |
| `terminalprotocol/`, `machinechannel/` | terminals and file access between two ends |
| [`policy/`](policy/README.md) | the access policy file: format and evaluation |
| [`recipe/`](recipe/README.md) | recipe files for machines that set themselves up |
| `derpquic/`, `nodetls/` | the relay protocol, client and server, and the certificate a relay is known by |
| `nodelifecycle/` | a relay's registration, health and drain with the server |
| `nodemesh/`, `edgelimits/`, `relaylimits/` | what relays and edges agree on |
| `runtimeargs/` | the startup arguments `pbh` writes for a node's relay and edge |
| `reporting/`, `redact/` | error reports and what is removed from them |
| `testdata/` | shared fixtures and vectors |
| `docs/contracts/` | the health report every part publishes |

## Licence

MIT, see [LICENSE](LICENSE).
