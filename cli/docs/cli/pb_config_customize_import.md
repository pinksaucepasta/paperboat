## pb config customize import

Validate and replace local preferences from a JSON file

### Synopsis

Validate the JSON preferences document, then replace local customization with its contents. A failed validation leaves the current preferences in place.

Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config customize import <file> [flags]
```

### Examples

```
  pb config customize import preferences.json
```

### Options

```
  -h, --help   help for import
      --json   print machine-readable JSON
```

### SEE ALSO

* [pb config customize](pb_config_customize.md)	 - Import, check or reset local shortcuts, command defaults and appearance

