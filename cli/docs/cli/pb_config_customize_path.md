## pb config customize path

Print the local preference file path

### Synopsis

Print the location of the local customization document. Use this path when editing or backing up preferences outside the CLI.

Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config customize path [flags]
```

### Options

```
  -h, --help   help for path
      --json   print machine-readable JSON
```

### SEE ALSO

* [pb config customize](pb_config_customize.md)	 - Import, check or reset local shortcuts, command defaults and appearance

