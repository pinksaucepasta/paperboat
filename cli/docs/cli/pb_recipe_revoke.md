## pb recipe revoke

Revoke a recipe and remove its machines

### Synopsis

Revoke a recipe: its token stops working and every machine paired from it is
removed. In a terminal pb shows what changes and asks you to type the recipe's
name. In a script it prints a confirmation code; run it again with --confirm <code>,
which applies exactly the version that was shown. Use pb recipe rotate instead to
replace a leaked token and keep the machines.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recipe revoke <name> [flags]
```

### Examples

```
  pb recipe revoke ci
  pb recipe revoke ci --confirm 7RT2WD
```

### Options

```
      --confirm string   the confirmation code a script got from the run without --confirm
  -h, --help             help for revoke
      --json             print JSON
```

### SEE ALSO

* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines

