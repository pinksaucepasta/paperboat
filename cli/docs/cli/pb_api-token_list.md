## pb api-token list

List API tokens

### Synopsis

List the API tokens of the active workspace: your own, or every member's when
you are an owner or admin. The table shows each token's name, id, creator,
expiry, last use, state and whether a scope narrows it. Secrets are never
shown again after creation.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb api-token list [flags]
```

### Examples

```
  pb api-token list
  pb api-token list --all
  pb api-token list --json
```

### Options

```
      --all         show every item, up to 10000
  -h, --help        help for list
      --json        print JSON
      --limit int   show at most this many items (1-200) (default 50)
```

### SEE ALSO

* [pb api-token](pb_api-token.md)	 - Create, list and revoke workspace API tokens

