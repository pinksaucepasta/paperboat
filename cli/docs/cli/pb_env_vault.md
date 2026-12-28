## pb env vault

Manage vaults: sets of variables for machines made from a recipe

### Synopsis

A vault is a separate set of variables, for example canary-env. Machines made from a recipe
that lists it under env.vaults get them, even with nobody online; your other machines don't.
On a machine set up by a recipe, a variable set for you or the machine wins over the vault's.
Add variables with pb env set <name> --vault <vault> or pb env import .env --vault <vault>.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env vault [flags]
```

### Options

```
  -h, --help   help for vault
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env vault create](pb_env_vault_create.md)	 - Create a vault
* [pb env vault delete](pb_env_vault_delete.md)	 - Delete a vault and its variables
* [pb env vault list](pb_env_vault_list.md)	 - List the workspace's vaults

