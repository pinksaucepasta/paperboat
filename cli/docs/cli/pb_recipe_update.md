## pb recipe update

Change a recipe from its file

### Synopsis

Change a recipe to what its file now says; the recipe is named by the file's base
name. The token stays the same. Online machines from the recipe apply the new
revision at once (tags change server-side; ENV, config and tunnel sections
are created, changed or removed on each machine).

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recipe update -f <file> [flags]
```

### Examples

```
  pb recipe update -f ci.jsonc
```

### Options

```
  -f, --file string   the recipe file (.jsonc)
  -h, --help          help for update
      --json          print JSON
```

### SEE ALSO

* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines

