## pb env vault create

Create a vault

### Synopsis

Create a vault in the active workspace. Its key is made on this computer, so unlock your
variables first with pb env unlock. Names use lowercase letters, digits and -, up to 63 characters.

JSON output is supported with --json.

```
pb env vault create <vault> [flags]
```

### Examples

```
  pb env vault create staging
```

### Options

```
  -h, --help   help for create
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

