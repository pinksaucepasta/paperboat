## pb env vault list

List the workspace's vaults

### Synopsis

List the vaults of the active workspace and the recipes that read each. A vault holds variables that only machines set up by a recipe that lists it get. Values are never printed.

JSON output is supported with --json.

```
pb env vault list [flags]
```

### Options

```
  -h, --help   help for list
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

