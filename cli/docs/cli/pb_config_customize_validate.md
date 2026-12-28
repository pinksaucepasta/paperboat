## pb config customize validate

Validate preferences without executing any action

### Synopsis

Check the current preference document for invalid keys, values, and command expansions. Validation does not execute a shortcut or change preferences.

Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config customize validate [flags]
```

### Options

```
  -h, --help   help for validate
      --json   print machine-readable JSON
```

### SEE ALSO

* [pb config customize](pb_config_customize.md)	 - Import, check or reset local shortcuts, command defaults and appearance

