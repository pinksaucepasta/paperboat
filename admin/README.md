# admin

## What it is

The operator panel of a Paperboat installation: accounts, teams, regions and servers, releases, settings, audit log
and announcements. It is a Next.js app of its own, on its own origin, with its own operator sign-in.

## How it works

The browser talks only to the panel. The panel forwards each call to the control plane, which authenticates the
operator, checks the role and writes the audit log.

```
browser ── admin (Next.js, /api/v1/*) ── control plane (/v1/admin/*)
                     └── /api/status/* ── status page
```

- Theme, app frame, lists and dialogs come from [`../packages/ui`](../packages/ui/README.md), imported as `@/…`.
- API types are generated from `../server/docs/openapi.json`, never edited by hand.
- The status section is optional and reads the status page's admin API.

## Run it

`make dev` at the repository root runs the panel together with the control plane. To run the panel alone, against a
server that already runs:

```sh
bun install                      # once, installs the whole workspace
cd admin
ADMIN_PAPERBOAT_SERVER_URL=<server> ADMIN_ORIGIN=http://localhost:3000 bun run dev
```

The server accepts the panel's writes only from the origin in its `PAPERBOAT_ADMIN_ORIGIN`.
`bun run build` and `bun run start` serve the production build.

## Test it

```sh
bun run test            # unit tests in lib/
bun run check           # API types, type check, lint, tests and build
bun run api:types       # regenerate ../packages/ui/lib/api-schema.d.ts after a server contract change
bun run browser:check   # every page in a browser against a stand-in server; build first
```

The browser check needs `PW_MODULE` and `PW_CHROMIUM`; the top of `tools/check-admin.mjs` says how to run it.

## Settings

| Name | Meaning |
|---|---|
| `ADMIN_ORIGIN` | The panel's own address in the browser. Required. |
| `ADMIN_PAPERBOAT_SERVER_URL` | The control plane. Required. |
| `PAPERBOAT_CONSOLE_CLIENT_IP_KEY` | A random key shared by console or admin panel and the server. The pages sign each visitor's IP address with it, so the server can trust it for sign-in limits and the audit log. pbh and make dev create it. |
| `STATUS_API_URL`, `STATUS_ADMIN_TOKEN` | The status page the Status section manages. Optional. |

Every variable the panel reads is in [`.env.example`](.env.example). Those the browser also gets are read in
[`../packages/ui/lib/runtime-config.ts`](../packages/ui/lib/runtime-config.ts).

## Layout

| Path | What |
|---|---|
| `app/(panel)/` | one folder per section of the panel |
| `app/api/` | the routes that forward to the control plane and the status page |
| `app/login/`, `app/link/` | operator sign-in and one-time admin links |
| `components/` | the panel's own screens and dialogs, grouped by section |
| `lib/` | API client and the logic behind the sections, tests beside it |
| `lib/server/` | server-only code: sessions, control plane, status provider |
| `tools/` | browser checks, screenshots and their stand-in server |
| `deploy/` | the Dockerfile of the panel image |

## Licence

AGPL-3.0, see [LICENSE](LICENSE).
