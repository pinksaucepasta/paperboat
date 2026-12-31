## pb recipe create

Create a recipe from a file and print its token once

### Synopsis

Create a recipe from a .jsonc file (JSON with comments); its name is the file's base name (ci.jsonc
makes ci). The file is checked on this computer first, with file:line:col errors.
The token is made here and printed once: save it as the secret PB_RECIPE. Paperboat
stores only a hash of it, and holds no key to the ENV vaults the recipe reads.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recipe create -f <file> [flags]
```

### Examples

```
  pb recipe create -f ci.jsonc
  pb recipe create -f ci.jsonc --workspace acme
```

### Options

```
  -f, --file string   the recipe file (.jsonc)
  -h, --help          help for create
      --json          print JSON (the token included, once)
```

### SEE ALSO

* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines

