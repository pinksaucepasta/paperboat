# marketing

## What it is

The Paperboat website: home, features, pricing, comparisons, blog and legal pages. It is a static Astro site, light
theme only, served by Cloudflare Workers.

## How it works

```
src/pages ── astro build ──> dist/ ── Cloudflare Workers (wrangler.jsonc, static assets)
```

- Addresses and plan limits are read from the control plane (`GET /v1/client-configuration`), never written into
  page text.
- `tools/og.mjs` draws one share image per page into `dist/og/`, and writes `llms.txt`, on every build.
- Brand tokens, fonts and the mark come from [`../brand`](../brand/README.md).

Rules for page text:

- No advertising words ("seamless", "supercharge", "robust", "in today's world").
- No speed claims nobody measured ("in seconds", "in a minute").
- Never call our own text honest or plain.
- At most three em dashes per page.

## Run it

From `marketing/`, after `bun install` at the repository root:

```sh
cp .env.example .env     # then set the addresses in it
bun run dev              # development server
bun run build            # needs PAPERBOAT_SITE_URL
bun run preview          # serve the build
```

## Test it

```sh
bun run check            # types
bun run check:status     # the footer's status line is never green without fresh data
bun run check:site       # after a build: titles, links, commands, claims, share images, structured data
bun run check:brand      # the logo downloads in public/brand/ are what tools/brand-assets.mjs draws
bun run format:check
```

`check:site` runs every `pb` command the pages show against a built `pb`, and every `pbh` command against its man
pages, so a renamed command or flag fails here. `test/report-abuse.mjs`, run by hand, drives the abuse report form in a browser
against a stand-in API.

After a brand change, `bun run brand` draws the downloads again.

## Settings

Every name and its meaning is in [`.env.example`](.env.example): the API address, the site, source and docs
addresses, and the optional analytics and social links.

## Layout

| Path | What |
|---|---|
| `src/pages/` | one file per page |
| `src/components/`, `src/layouts/` | shared parts and page frames |
| `src/blog/`, `src/compare/` | blog posts and comparison pages |
| `src/*.ts` | the data behind the pages: features, pricing, legal, navigation |
| `src/styles/`, `src/assets/` | styles and images |
| `public/` | files served as they are |
| `test/` | site checks, and the stand-in API CI builds against |
| `tools/` | share images (`og.mjs`), logo downloads (`brand-assets.mjs`) |
| `astro.config.ts`, `wrangler.jsonc` | the build and the Worker |

## Licence

MIT, see [LICENSE](../LICENSE). Fonts and icons come from npm packages; their licences are in
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
