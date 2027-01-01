# Documentation site

`site/` is the user guide, published with [Mintlify](https://mintlify.com/docs): `site/docs.json` names the pages, their
order and the fonts (Figtree and Geist, which Mintlify fetches by name).

Preview it with Mintlify's command line:

```sh
cd docs/site && npx mint dev
```

`site/reference/pb.mdx` and `site/reference/pbh.mdx` are generated from the commands' help texts. Do not edit them; after
changing a command, run in `cli/` or `helper/`:

```sh
go test ./cmd/pb -run '^TestCLIReference$' -count=1 -args -update-cli-docs     # in cli/
go test ./cmd/pbh -run '^TestCLIReference$' -count=1 -args -update-cli-docs    # in helper/
```

`site/favicon.svg` and `site/logo/` carry the mark of [`brand/`](../brand/README.md); a check keeps them equal.

## Licence

MIT, see [LICENSE](../LICENSE). The Paperboat name and logo are not covered: see [TRADEMARKS.md](../TRADEMARKS.md).
