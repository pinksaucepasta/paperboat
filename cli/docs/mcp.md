# MCP servers

Publish an MCP server (Streamable HTTP) that runs on one of your machines, so agents can use it with no public
port. A published server is a tunnel underneath (one engine, a distinct product, as with previews versus tunnels):
it counts as one tunnel toward your plan's tunnel limit. The commands are in the [`pb mcp` reference](cli/pb_mcp.md).

## Publish a server

On the machine that runs the server:

```console
pb mcp publish docs --port 3000
pb mcp publish docs --from http://127.0.0.1:3000 --path /mcp --team
pb mcp publish db --port 8808 --allow-tool query --allow-tool schema
```

- The machine must be enrolled (`pb pair`). The name is 1 to 63 letters, digits, `.`, `_` or `-`.
- `--port` serves `http://127.0.0.1:PORT`; `--from` takes an `http`, `https`, `h2c` or `unix` origin. `--path` is the
  server's endpoint on that origin (default `/mcp`).
- **Access is private by default: only you.** `--team` lets the members of the workspace's team that you give
  access use it. There is no public option; a public MCP server is refused.
- `pb mcp publish` returns once the request is accepted; `--wait` waits until the tunnel underneath is ready.
- `pb mcp list` shows the servers you can use: name, machine, access, tools (`all`, or how many are allowed) and the
  cloud URL. `pb mcp stop docs` stops publishing (the server on your machine keeps running) and frees the
  tunnel it used.

A recipe publishes servers when a machine pairs: see the `"mcp"` section in the
[recipe reference](../../shared/recipe/README.md).

## Two ways in

| | Local agents | Cloud agents |
|---|---|---|
| Who | an agent on a computer where `pb` is signed in | an agent that runs in the cloud |
| How | `pb mcp connect docs` prints a local URL | the server's HTTPS URL from `pb mcp list` |
| Sign-in | your `pb` sign-in; nothing else | OAuth (WorkOS AuthKit) |
| Encryption | **end-to-end encrypted**, peer to peer where possible | TLS ends at Paperboat's edge |

**Local agents.** `pb mcp connect docs` runs in the foreground (Ctrl-C ends it), listens on `127.0.0.1` and prints
`http://127.0.0.1:PORT/mcp` (`--json` prints `{"server_id", "url"}`). Point your agent's MCP client at that URL. The
connection uses the same end-to-end encrypted peer network as `pb access machine`, authorized by your `pb` identity,
so the agent needs no other login and Paperboat's edge never sees the traffic in clear. `--listen` picks another
address; `0.0.0.0` or a LAN address opens the URL to your network, with a warning. For a team machine you need the
team's `private_access` grant for the server's port; a recipe-paired machine gets it from the recipe's `reach`
(`{"dst": ["tag:tools"], "allow": ["private_access"], "ports": [3000]}`).

**Cloud agents.** Use the server's HTTPS URL and sign in with OAuth. This path terminates TLS at Paperboat's edge,
like browser previews, so Paperboat's edge sees the traffic in clear: it is **not** end-to-end encrypted. Choose the
local way in when that matters.

## Which tools agents may call

By default every tool is allowed. `--allow-tool NAME` (repeat it) at publish time, or later:

```console
pb mcp tools docs                          # show the list
pb mcp tools docs --allow search --allow fetch
pb mcp tools docs --allow-all
```

The list is checked on the machine that runs the server, for both ways in: a `tools/call` for a tool that is not on
the list is refused with a JSON-RPC error before it reaches the server. Only someone who may manage the server can
change the list; `pb mcp tools` says so when you cannot.

## Audit

Every `tools/call` is audited with who called, which server, which tool and whether it was allowed or refused. The
arguments and the result are never recorded.

## Limits

Each MCP server counts as one tunnel toward the plan's tunnel limit (`pb tunnel list` shows the tunnel underneath).
Stopping the server frees its place.
