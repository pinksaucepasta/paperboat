## pb config customize reset

Reset only local CLI preferences; keep account and connection settings

### Synopsis

Remove local shortcuts, command defaults, and appearance choices. This preserves sign-in credentials, configured server, and remote resource state; the confirmation asks before the reset.

Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config customize reset [flags]
```

### Options

```
  -h, --help   help for reset
      --json   print machine-readable JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb config customize](pb_config_customize.md)	 - Import, check or reset local shortcuts, command defaults and appearance

