# Contributing

Thanks for helping. Paperboat is young and changes quickly, so a short conversation first
saves wasted work.

- **Bugs:** open an issue with your `pb version`, OS, and what `pb doctor` reports.
- **Small fixes** (typos, docs, obvious bugs): send a pull request.
- **Features or behaviour changes:** open an issue first and wait for agreement before
  writing code.

## Pull requests

- One change per pull request, with a test that fails without it where possible.
- Run `make test` (and `bun run check` in `console/` for console changes) before pushing.
- Describe what broke or what is missing, the cause, and how you checked the fix.

Push a branch and open the pull request: CI does the rest. `make hooks` checks formatting before you commit and push.

## Where things go

- The table in the [README](README.md#repository) names the packages. Code that two of them need goes to `shared/` (Go) or
  `packages/ui/` (web).
- Root `tools/` holds only what several packages or the whole repository use. What one package needs lives in that
  package's own `tools/`. Nothing belongs in both.
- Every package has a README: its name and what it is, then the headings **How it works**, **Run it**, **Test it**,
  **Settings**, **Layout** and **Licence**, in this order. CI checks them.
- Documentation for users is on the documentation site (`docs/site/`), not in the packages.

## Your agreement

Your pull request asks you to agree to the [Contributor License Agreement](CLA.md). You keep
your rights in your work.

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md).
