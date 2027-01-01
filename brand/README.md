# brand

## What it is

The Paperboat brand in one place: design tokens, fonts, base styles, the mark and the favicons. The website
(`marketing/`) and the status page (`status/`) import it, so nothing is copied.

## How it works

```
brand ──> marketing
      └─> status        (status/public/ links to the favicons here)
```

- `styles/brand.css` imports the fonts and defines every token: colour, type scale, spacing and radius, plus base
  element styles, the focus ring and `.skip`.
- `src/brand.ts` holds `boatPath`, the mark on its 10 × 6 cell grid.
- The website has its own favicon, the blue boat alone.

## Run it

There is nothing to start: run [`marketing`](../marketing/README.md) or [`status`](../status/README.md).
`bun install` at the repository root installs the whole workspace, fonts included.

## Test it

The package has no tests of its own. A change here changes both sites, so build both:

```sh
cd marketing && bun run build    # needs PAPERBOAT_SITE_URL, see marketing/.env.example
cd ../status && bun run build
```

## Settings

None.

## Layout

| Path | What |
|---|---|
| `styles/` | `brand.css`: fonts, tokens and base styles |
| `src/` | `brand.ts`, the mark's path |
| `src/components/` | `Mark.astro` and `Lockup.astro` (mark and wordmark) |
| `public/` | `favicon.svg`, `favicon.ico`, `apple-touch-icon.png` |

## Licence

MIT, see [LICENSE](../LICENSE). The Paperboat name and logo are not covered: see
[TRADEMARKS.md](../TRADEMARKS.md).
