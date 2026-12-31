## pb env vault create

Create a vault

### Synopsis

Create a vault in the active workspace. Its key is made on this computer, so unlock your
variables first with pb env unlock. Names use lowercase letters, digits and -, up to 63 characters.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb env vault](pb_env_vault.md)	 - Manage vaults: sets of variables for machines made from a recipe

