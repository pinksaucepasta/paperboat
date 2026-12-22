## pb env vault delete

Delete a vault and its variables

### Synopsis

Delete a vault and its variables. A vault a recipe still reads cannot be deleted:
remove it from the recipe's env.vaults and run pb recipe update first.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env vault](pb_env_vault.md)	 - Manage vaults: sets of variables for machines made from a recipe

