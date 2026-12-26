## pb config sync schema

Print the config sync file JSON Schema

### Synopsis

Print the JSON Schema of config-sync.jsonc, the shared file in a repository and a
machine's own file, for editors and AI agents that write it. The schema is built into pb,
so this command works offline and needs no sign-in. Its $id names this release; each
release also publishes it as config-sync.schema.json, which a file's "$schema" key can point at.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config sync schema [flags]
```

### Examples

```
  pb config sync schema > config-sync.schema.json
```

### Options

```
  -h, --help   help for schema
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

