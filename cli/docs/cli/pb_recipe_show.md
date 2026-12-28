## pb recipe show

Show a recipe, its file and its machines

### Synopsis

Show one recipe: its revision, public token id, expiry and creator, the file as it
was created or last updated (comments kept), and every machine paired from it with
whether it is online, which revision it applied and any section that failed to
apply.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recipe show <name> [flags]
```

### Examples

```
  pb recipe show ci
  pb recipe show ci --json
```

### Options

```
  -h, --help   help for show
      --json   print JSON
```

### SEE ALSO

* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines

