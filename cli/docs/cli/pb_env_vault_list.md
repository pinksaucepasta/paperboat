## pb env vault list

List the workspace's vaults

### Synopsis

List the vaults of the active workspace and the recipes that read each. A vault holds variables that only machines set up by a recipe that lists it get. Values are never printed.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env vault list [flags]
```

### Options

```
  -h, --help   help for list
      --json   print JSON
```

### SEE ALSO

* [pb env vault](pb_env_vault.md)	 - Manage vaults: sets of variables for machines made from a recipe

