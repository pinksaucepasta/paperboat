## pb config sync init

Create an empty machine configuration without overwriting existing files

### Synopsis

Create a protected empty machine configuration at its authoritative local path. An existing file is preserved and reported as an error. Edit the created file to define repository choices and explicit synchronization path rules.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config sync init [flags]
```

### Options

```
  -h, --help   help for init
      --json   print the initialized path as JSON
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

