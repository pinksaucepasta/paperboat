## pb recipe schema

Print the recipe file JSON Schema

### Synopsis

Print the JSON Schema of the recipe file, for editors and AI agents that write it.
The schema is built into pb, so this command works offline and needs no sign-in.
Its $id names this release; each release also publishes it as recipe.schema.json,
which a file's "$schema" key can point at.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recipe schema [flags]
```

### Examples

```
  pb recipe schema > recipe.schema.json
```

### Options

```
  -h, --help   help for schema
```

### SEE ALSO

* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines

