## pb env vault delete

Delete a vault and its variables

### Synopsis

Delete a vault and its variables. A vault a recipe still reads cannot be deleted:
remove it from the recipe's env.vaults and run pb recipe update first.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env vault delete <vault> [flags]
```

### Examples

```
  pb env vault delete staging
```

### Options

```
  -h, --help   help for delete
      --json   print JSON
```

### SEE ALSO

* [pb env vault](pb_env_vault.md)	 - Manage vaults: sets of variables for machines made from a recipe

