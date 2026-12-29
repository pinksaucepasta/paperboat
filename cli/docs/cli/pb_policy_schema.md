## pb policy schema

Print the policy file JSON Schema

### Synopsis

Print the JSON Schema of the workspace policy file, for editors that check and
complete the file as you type. The schema is built into pb, so this command
works offline and needs no sign-in; its $id names this release, and the server of
the same release serves the same file. Each release also publishes it as policy.schema.json.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb policy schema [flags]
```

### Examples

```
  pb policy schema > policy.schema.json
```

### Options

```
  -h, --help   help for schema
```

### SEE ALSO

* [pb policy](pb_policy.md)	 - Read, test and change the workspace access policy

