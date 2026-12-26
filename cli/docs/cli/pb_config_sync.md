## pb config sync

Validate and apply this machine's configuration file

### Synopsis

Inspect, initialize, validate, or apply this machine's authoritative configuration file. The file defines repository choices and explicit path rules. Validate the effective configuration before applying a confirmed change to the enrolled machine's synchronization assignment.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config sync [flags]
```

### Examples

```
  pb config sync path
  pb config sync validate
  pb config sync apply
```

### Options

```
  -h, --help   help for sync
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync
* [pb config sync apply](pb_config_sync_apply.md)	 - Apply the reviewed file configuration to this machine
* [pb config sync init](pb_config_sync_init.md)	 - Create an empty machine configuration without overwriting existing files
* [pb config sync path](pb_config_sync_path.md)	 - Show the authoritative machine configuration path
* [pb config sync schema](pb_config_sync_schema.md)	 - Print the config sync file JSON Schema
* [pb config sync validate](pb_config_sync_validate.md)	 - Review the effective file configuration on this machine

