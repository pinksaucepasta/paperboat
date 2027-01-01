## pb config sync validate

Review the effective file configuration on this machine

### Synopsis

Read this machine's configuration, resolve its repositories and explicit mapped paths, and preview the safe effective synchronization projection. Use --repository with the name of a connected repository to select the first one. Validation does not apply a new machine assignment or start synchronization.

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
      --repository string   name of the connected repository to start with (pb config repository list)
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

