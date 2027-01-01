# console

## What it is

The Paperboat web console: machines, terminals, files, tunnels, ENV, teams and billing in the browser. It is a
Next.js app (App Router) with shadcn/ui on Base UI, TanStack Query and nuqs.

## How it works

The browser calls only the console. Terminals and files are end-to-end encrypted between the browser and the
machine; the server introduces the two and never sees the contents.

```
browser ── console /api/v1/* ── control plane /v1/*       (data)
browser ── relay or direct connection ── your machine     (terminals, files)
```

- **Sign-in.** The control plane owns the session. `app/auth/` takes the browser through the sign-in provider, and
  `proxy.ts` sends visitors without a session to it.
- **Data.** `/api/v1/*` is a same-origin relay: it checks the origin on writes and adds the CSRF token server-side.
  The control plane authorizes every call.
- **Encrypted parts.** The terminal connection and the ENV vault are pb's own Go code, compiled to WebAssembly from
  `../cli/cmd/` and run in web workers. Terminals render with `@wterm/dom` on the Ghostty VT core; `patches/` holds
  our changes to it.
- **Shared parts.** Theme, app frame, lists and dialogs come from [`../packages/ui`](../packages/ui/README.md).

Before changing a screen, read [DESIGN.md](../DESIGN.md) for how it looks and speaks and
[packages/ui/docs/pages.md](../packages/ui/docs/pages.md) for how it is built. [docs/server.md](docs/server.md) says what the console can and
cannot learn from the server.

## Run it

`make dev` at the repository root runs the console together with the control plane. To run the console alone:

```sh
bun install                 # once, installs the whole workspace
cd console
bun run dev                 # builds the WebAssembly parts first; needs Go
```

Put the settings below in `console/.env.local`. `bun run build` and `bun run start` serve the production build.

## Test it

```sh
bun run test         # unit tests in lib/
bun run check        # API types, types, lint, WebAssembly, tests and build
bun run format       # Prettier; format:check to verify
bun run api:types    # regenerate ../packages/ui/lib/api-schema.d.ts from ../server/docs/openapi.json
bun run api:responses
```

The API types and `lib/api-responses.generated.json` are generated: run the last two after a server contract change,
never edit them. The browser checks are `tools/check-*`, run against the development console with stubbed answers;
each says at its top how to run it.

## Settings

| Name | Meaning |
|---|---|
| `PAPERBOAT_SERVER_URL` | The control plane. |
| `WORKOS_CLIENT_ID`, `WORKOS_REDIRECT_URI` | The sign-in client; the redirect address also fixes the console's origin. |
| `PAPERBOAT_CONSOLE_CLIENT_IP_KEY` | A random key shared by console or admin panel and the server. The pages sign each visitor's IP address with it, so the server can trust it for sign-in limits and the audit log. pbh and make dev create it. |

Every variable the console reads is in [`.env.example`](.env.example).

## Layout

| Path | What |
|---|---|
| `app/(console)/` | the pages |
| `app/(terminal)/` | the full-window terminal |
| `app/api/`, `app/auth/` | the relay to the control plane, and sign-in |
| `components/` | screens and dialogs, grouped by section |
| `lib/` | API client and logic, tests beside it |
| `lib/terminal/`, `lib/envvault/` | the encrypted terminal connection and the ENV vault |
| `public/terminal/` | the terminal runtime, served as built |
| `patches/` | changes to third-party packages |
| `tools/` | WebAssembly builds and browser checks |
| `deploy/` | the Dockerfile of the console image |

## Licence

AGPL-3.0, see [LICENSE](LICENSE).
