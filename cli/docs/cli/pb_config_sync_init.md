## pb config sync init

Create an empty machine configuration without overwriting existing files

### Synopsis

Create an empty machine configuration without overwriting existing files

Create a protected empty machine configuration at its authoritative local path. An existing file is preserved and reported as an error. Edit the created file to define repository choices and explicit synchronization path rules.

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

