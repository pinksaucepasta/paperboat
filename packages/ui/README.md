# packages/ui

## What it is

The parts the console and the admin panel share: theme, primitives, app frame, lists and dialogs. It is a library
in the Bun workspace with no app of its own.

## How it works

Both apps import these files by path, as `@/…`, not by package name. An app's own folder is searched first, then
this one:

```
@/components/button  ->  console/components/button   (if it exists)
                     ->  packages/ui/components/button
```

[DESIGN.md](../../DESIGN.md) is the design these parts implement, [docs/pages.md](docs/pages.md) how a page is built from them.

- A part moves here as soon as both apps need it.
- A file may not exist here and in an app at once: `lib/one-copy.test.ts` fails on it.
- The shadcn components in `components/ui/` are added with the shadcn tool and not edited by hand;
  `shadcn.sha256` records them.

## Run it

There is nothing to start. Run [`console`](../../console/README.md) or [`admin`](../../admin/README.md): both pick
up changes here at once. `bun install` at the repository root installs the whole workspace.

## Test it

From `packages/ui/`:

```sh
bun run test      # unit tests in lib/
bun run check     # type check, lint and tests
bun run format    # Prettier; format:check to verify
```

A change here changes both apps, so run the check of `console/` and `admin/` too.

## Settings

None of its own. The public settings a running app reads are parsed in `lib/runtime-config.ts`; each app's README
lists what it needs.

## Layout

| Path                                                        | What                                                                                                  |
| ----------------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| `components/`                                               | app frame, lists, dialogs, sign-in and other shared screens                                           |
| `components/ui/`                                            | shadcn components, as generated                                                                       |
| `components/dns/`                                           | the domain list and DNS records                                                                       |
| `components/selfhost/`                                      | screens for self-hosted servers                                                                       |
| `hooks/`                                                    | shared React hooks                                                                                    |
| `lib/`                                                      | request handling, formatting, error reporting, runtime settings and the API schema, tests beside them |
| `styles/`                                                   | the theme: global styles, tokens and fonts                                                            |
| `tools/`                                                    | the licence notices of a build, and the text measuring of the browser checks                          |
| `licenses/`                                                 | licence texts the notices add                                                                         |
| `next.shared.ts`, `tsconfig.base.json`, `eslint.config.mjs` | the Next, TypeScript and lint settings of both apps                                                   |

## Licence

MIT, see [LICENSE](../../LICENSE). The console and admin panel it is built into are AGPL-3.0.
