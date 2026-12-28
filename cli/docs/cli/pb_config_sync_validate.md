## pb config sync validate

Review the effective file configuration on this machine

### Synopsis

Read this machine's configuration, resolve its repositories and explicit mapped paths, and preview the safe effective synchronization projection. Use --repository for initial repository selection. Validation does not apply a new machine assignment or start synchronization.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config sync validate [flags]
```

### Examples

```
  pb config sync validate
  pb config sync validate --repository config-repo --json
```

### Options

```
  -h, --help                help for validate
      --json                print safe effective projection as JSON
      --repository string   registered repository ID or name for initial bootstrap
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

